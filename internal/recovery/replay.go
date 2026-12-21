package recovery

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// Replay applies to the pages of pool the records of log from LSN from on, then
// every new record as soon as it is durable, until it has to stop. It is the redo
// of Recover that never ends: it is how a replica, whose log is filled by the
// replication, keeps its pages up to date.
//
// from must be FirstLSN or the LSN of a record (the RedoLSN of a checkpoint, the
// end of what a previous Replay applied).
//
//   - It applies each record to the pages with the code of redo, one record at a
//     time, in order. The page LSN makes it safe to apply a record twice: a record
//     that a page already has is skipped, so Replay can start before the point it
//     reached last time.
//   - It waits with log.WaitFlushed, reads with a new Reader every time, and
//     applies only the records whose end is at most the LSN that WaitFlushed
//     returned: it never applies a record that is not durable. The pages are
//     written to disk by the pool, as they are for any other change: the pool
//     flushes the log before it writes a page.
//   - It holds mu while it applies the records that it read (one batch), and
//     never while it waits for the log: the readers of the pages (the statements
//     of the replica) take the same lock, and must be able to run while nothing
//     arrives.
//   - It undoes nothing, appends nothing to the log and does not touch the control
//     file: the log of a replica is the one of the primary, and the transactions
//     that are not finished stay as the primary wrote them. That is the job of a
//     recovery, when the replica becomes a primary.
//   - It returns nil when ctx is canceled (a wanted stop), wal.ErrClosed when the
//     log is closed, wal.ErrBadLSN if from is before FirstLSN, and an error that
//     wraps ErrInconsistent when a record does not match the pages, when a record
//     cannot be decoded, or when from is not the LSN of a record (the log is
//     durable beyond the position that Replay is at, and nothing can be read
//     there). It stops at the first error: the records after it are not applied.
func Replay(ctx context.Context, log *wal.Log, pool *buffer.Pool, from wal.LSN, mu sync.Locker) error {
	if from < wal.FirstLSN {
		return wal.ErrBadLSN
	}
	pos := from
	for {
		flushed, err := log.WaitFlushed(ctx, pos)
		if err != nil {
			if ctx.Err() != nil {
				return nil // a wanted stop
			}
			return err
		}
		reader, err := log.NewReader(pos)
		if err != nil {
			return err
		}
		start := pos
		mu.Lock()
		for reader.Next() {
			end := reader.EndLSN()
			if end > flushed { // its end is not durable yet
				break
			}
			if _, _, err := redoRecord(pool, reader.Record()); err != nil {
				mu.Unlock()
				_ = reader.Close() // the error of the record is the one that matters
				return err
			}
			pos = end // only once the record is applied
		}
		mu.Unlock()
		if err := errors.Join(reader.Err(), reader.Close()); err != nil {
			return err
		}
		if pos == start {
			// The log is durable beyond pos, but nothing can be read there.
			return fmt.Errorf("%w: no record at LSN %d", ErrInconsistent, pos)
		}
	}
}
