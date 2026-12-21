package replication

import (
	"bufio"
	"context"
	"fmt"
	"net"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// Follow connects to the primary at addr (TCP) and keeps log, the log of the
// replica, the same as the primary's: it asks for the records from the end of log
// (log.EndLSN()), and appends every record it receives, as soon as it comes, in
// the order it comes.
//
//   - A record whose LSN is not log.EndLSN() is never appended: Follow returns
//     ErrDiverged. Appending it would give it another LSN than the primary's, and
//     an Append cannot be undone. Since a record that is in sequence gets the LSN
//     that it carries, the log of the replica stays byte for byte the log of the
//     primary.
//   - What it appends is made durable (log.Flush) before it waits for the next
//     frame, not after every record: the records that came together (read from
//     the connection without waiting) are flushed together. Whatever the way out
//     of Follow, everything it appended is durable when it returns.
//   - It returns nil when ctx is canceled (a wanted stop): the connection is
//     closed, which frees the read that waits for the primary.
//   - Otherwise it returns an error: the one of the dial (the address is in it),
//     the connection that is lost (the primary left or closed the connection,
//     which includes a primary that refuses the start: errors.Is io.EOF, or
//     io.ErrUnexpectedEOF in the middle of a frame), ErrBadFrame, ErrDiverged,
//     and the errors of the log (wal.ErrClosed...). There is no reconnection: the
//     caller calls Follow again, which resumes where the log ends.
func Follow(ctx context.Context, addr string, log *wal.Log) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil // a wanted stop
		}
		return fmt.Errorf("replication: dial %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()
	// Frees the read that waits for the primary when ctx ends.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := WriteStart(conn, log.EndLSN()); err != nil {
		return err
	}
	buffer := bufio.NewReader(conn)
	lsn := log.EndLSN()
	// Whatever the way out, what was appended is durable when Follow returns.
	defer func() { _ = log.Flush(lsn) }()
	for {
		if buffer.Buffered() == 0 {
			if err := log.Flush(lsn); err != nil {
				return err
			}
		}
		record, err := ReadRecord(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return nil // the read failed because ctx closed the connection
			}
			return fmt.Errorf("replication: connection to the primary lost: %w", err)
		}
		if record.LSN != log.EndLSN() {
			return ErrDiverged
		}
		lsn, err = log.Append(record)
		if err != nil {
			return err
		}
	}
}
