package server

import (
	"context"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// checkpointLoop takes a checkpoint (Checkpoint) every cfg.CheckpointInterval
// until ctx is canceled, then returns. Serve runs it in its own goroutine and
// waits for it before it returns, so that no checkpoint starts once Serve is over
// (Close must find the database quiet).
//
//   - With an interval of zero (or less) it returns at once: no checkpoint.
//   - On a tick, it takes no checkpoint if the log did not grow since the last
//     one (log.EndLSN unchanged): an idle server would otherwise write a record
//     per interval for nothing. The first tick compares with 0, so it always takes
//     one, unless the log is empty.
//   - A failed checkpoint is logged (logger.Error) and the loop goes on: the
//     database is the same after the error, and the next tick tries again.
//   - It never deletes a segment of the log: the old segments stay (RemoveBefore
//     is not called, here or in Checkpoint, for now).
func (s *Server) checkpointLoop(ctx context.Context) {
	if s.cfg.CheckpointInterval <= 0 {
		return // no checkpoint
	}
	lastLSN := wal.InvalidLSN
	ticker := time.NewTicker(s.cfg.CheckpointInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.replica.Load() {
				continue // a checkpoint writes in the log, which is the primary's
			}
			if s.fenced.Load() {
				continue // a fenced server writes nothing in its log
			}
			if lastLSN == s.log.EndLSN() {
				continue // no log growth, skip checkpoint
			}
			if err := s.Checkpoint(); err != nil {
				s.logger.Error("checkpoint failed", "err", err)
			} else {
				lastLSN = s.log.EndLSN()
			}
		}
	}

}
