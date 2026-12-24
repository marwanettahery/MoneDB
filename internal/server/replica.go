package server

import (
	"context"
	"errors"
	"time"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/executor"
	"github.com/marwanettahery/MoneDB/internal/recovery"
	"github.com/marwanettahery/MoneDB/internal/replication"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// DefaultReconnectInterval is the ReconnectInterval of a replica that does not
// set one.
const DefaultReconnectInterval = time.Second

// ErrNotReplica is returned by Promote on a server that is not a replica.
var ErrNotReplica = errors.New("server: not a replica")

// A replica (Config.ReplicaOf) is a server that follows a primary:
//
//   - New does not run recovery.Recover: its undo would write in the log, and the
//     log of a replica must stay the primary's, record for record. It opens the
//     catalog and builds an executor without a transaction manager (it cannot
//     log), and does not create txns.
//   - Serve starts followLoop and replayLoop (and stops them with ctx): the first
//     fills the log of the replica, the second applies it to the pages.
//   - It is read-only: execute refuses everything but a SELECT with the error
//     "ERROR: read-only replica: only SELECT is allowed", before it touches
//     anything. A SELECT runs on a catalog that execute opens again every time
//     (catalog.Open), because the tables of the primary appear in the pages and
//     the catalog in memory does not know it.
//   - It takes no checkpoint: a checkpoint writes in the log. checkpointLoop skips
//     its ticks as long as the server is a replica (and takes them again once
//     promoted).
//
// Promote makes a primary of a replica.

// ReplicationAddr is the address on which the server listens for replicas: the
// one that New bound (so "127.0.0.1:0" gives the real port). It is empty when
// Config.ReplicationAddr was empty.
func (s *Server) ReplicationAddr() string {
	if s.replLn == nil {
		return ""
	}
	return s.replLn.Addr().String()
}

// Promote makes a primary of a replica, and returns ErrNotReplica for a server
// that is not (a primary, or one that was already promoted).
//
// In this order:
//
//  1. stop followLoop and replayLoop, and wait until they are over (the replica
//     stops receiving, and stops applying);
//  2. under s.mu, run recovery.Recover on the log and the pool: the redo finds the
//     pages up to date and skips everything, and the undo rolls back the
//     transactions that the primary had not finished, with Undo records in the log
//     of the new primary;
//  3. build the transaction manager from the NextTxID that the recovery found, and
//     an executor that uses it;
//  4. only then let the statements write: the server is not a replica any more.
//
// If a step fails the error is returned and the server stays a replica that
// follows nothing. The command PROMOTE of the text protocol calls it (see execute).
func (s *Server) Promote() error {
	if !s.replica.Load() {
		return ErrNotReplica
	}
	if s.replicaCancel != nil {
		s.replicaCancel()
		s.replicaWG.Wait()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.replica.Load() {
		return ErrNotReplica // another PROMOTE won while this one was waiting
	}
	stats, err := recovery.Recover(s.log, s.pool)
	if err != nil {
		return err
	}
	s.txns = txn.NewManager(s.log, stats.NextTxID)
	cat, err := catalog.Open(s.pool)
	if err != nil {
		return err
	}
	s.exec = executor.New(cat, s.txns)
	s.replica.Store(false)
	return nil
}

// followLoop keeps the log of the replica the same as the primary's until ctx is
// canceled: replication.Follow on Config.ReplicaOf and, whenever it returns
// (the primary is not there yet, or left), a wait of ReconnectInterval and a new
// call, which resumes where the log ends. A Follow that returns because ctx ended
// ends the loop; any other return is logged (logger.Warn) and retried.
func (s *Server) followLoop(ctx context.Context) {
	interval := s.cfg.ReconnectInterval
	if interval == 0 {
		interval = DefaultReconnectInterval
	}
	for ctx.Err() == nil {
		err := replication.Follow(ctx, s.cfg.ReplicaOf, s.log)
		if ctx.Err() != nil {
			return // a wanted stop
		}
		s.logger.Warn("replica: connection to the primary lost", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// replayLoop applies the log of the replica to its pages until ctx is canceled:
// recovery.Replay from wal.FirstLSN (the page LSN skips what the disk already
// has, which is how a restarted replica catches up), with s.mu as the lock. An
// error that is not a stop is logged (logger.Error): the replica cannot go on.
func (s *Server) replayLoop(ctx context.Context) {
	if err := recovery.Replay(ctx, s.log, s.pool, wal.FirstLSN, &s.mu); err != nil {
		s.logger.Error("replica: cannot apply the log", "err", err)
	}
}
