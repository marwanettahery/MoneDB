package replication

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// Stream sends to w the records of log from LSN from on, then every new one as
// soon as it is durable, until it has to stop. It is the loop of one replica.
//
// from must be the LSN of a record, or the end of the durable log (a replica that
// is up to date).
//
//   - Before it sends anything, it returns wal.ErrBadLSN if from is before
//     FirstLSN, and ErrAhead if from is after log.FlushedLSN().
//   - A from that is not the LSN of a record cannot be told at once: the log reads
//     garbage there. It shows when the log is durable beyond the position that the
//     stream is at, and no record can be read there (the log reads it as its
//     end). Stream then returns ErrBadStart, instead of waiting for a log that
//     already grew. It is also what it returns if that happens later in the
//     stream.
//   - It waits with log.WaitFlushed, reads what is durable with log.NewReader
//     (a new Reader every time: a Reader that reached the end of the log stays
//     there), and sends the records whose end is at most the LSN that WaitFlushed
//     returned, with WriteRecord. It sends each record once, in order.
//   - It returns nil when ctx is canceled (a wanted stop), wal.ErrClosed when the
//     log is closed, and the error of w when a write fails (the replica left); the
//     errors of the log are returned as they are.
func Stream(ctx context.Context, log *wal.Log, w io.Writer, from wal.LSN) error {
	if from < wal.FirstLSN {
		return wal.ErrBadLSN
	}
	if from > log.FlushedLSN() {
		return ErrAhead
	}
	for {
		lsn, err := log.WaitFlushed(ctx, from)
		if err != nil {
			if ctx.Err() != nil {
				return nil // a wanted stop
			}
			return err
		}
		reader, err := log.NewReader(from)
		if err != nil {
			return err
		}

		start := from
		for reader.Next() {
			record := reader.Record()
			if reader.EndLSN() > lsn { // its end is not durable yet
				break
			}
			err := WriteRecord(w, record)
			if err != nil {
				_ = reader.Close() // the write error is the one that matters
				return err
			}
			from = reader.EndLSN() // only once the record is sent
		}
		if err := errors.Join(reader.Err(), reader.Close()); err != nil {
			return err
		}
		if from == start {
			// The log is durable beyond from, but nothing can be read there.
			return ErrBadStart
		}
	}
}

// Serve accepts the replicas that connect to ln, one goroutine per replica, until
// ctx is canceled. It owns ln and always closes it. For each connection it reads
// the start (ReadStart) and runs Stream on it, then closes the connection.
//
//   - A replica that leaves, sends a bad start or is ahead (ErrAhead) ends its own
//     connection only: the error is logged (logger.Warn) and Serve goes on.
//   - When ctx is canceled, the listener and the connections are closed, which
//     frees the goroutines, and Serve returns nil once every one has returned.
//   - Any other Accept error is logged and the loop goes on.
//
// It has the same shape as server.Serve.
func Serve(ctx context.Context, ln net.Listener, log *wal.Log, logger *slog.Logger) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() { _ = ln.Close() }() // Serve owns ln, whatever the way out
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil // a wanted stop, or the listener was closed
			}
			logger.Warn("accept replica", "error", err)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = conn.Close() }()
			// Frees a replica that is silent or that does not read.
			stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stopConn()
			from, err := ReadStart(conn)
			if err != nil {
				logger.Warn("read start", "error", err)
				return
			}
			err = Stream(ctx, log, conn, from)
			if err != nil {
				switch {
				case errors.Is(err, ErrAhead):
					logger.Warn("replica ahead", "from", from)
				case errors.Is(err, ErrBadStart):
					logger.Warn("replica bad start", "from", from)
				default:
					logger.Warn("stream replica", "from", from, "error", err)
				}
			}
		}()
	}
}
