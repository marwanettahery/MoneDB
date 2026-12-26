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

// ErrFenced is returned by Promote and Checkpoint on a fenced server (see Fence).
var ErrFenced = errors.New("server: fenced")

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
//
// A Follow that runs at the same time must not start a loop that Promote would
// not wait for: Promote holds s.followMu while it stops the loops, and it clears
// s.followAddr (the promoted server follows nobody).
func (s *Server) Promote() error {
	if !s.replica.Load() {
		return ErrNotReplica
	}
	if s.fenced.Load() {
		return ErrFenced
	}
	s.followMu.Lock()
	if s.replicaCancel != nil {
		s.replicaCancel()
		s.replicaWG.Wait()
	}
	s.followAddr = ""
	s.followCancel, s.followDone = nil, nil
	s.followMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.replica.Load() {
		return ErrNotReplica // another PROMOTE won while this one was waiting
	}
	if s.fenced.Load() {
		return ErrFenced // a Fence came while the loops were stopped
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
// canceled: replication.Follow on addr and, whenever it returns
// (the primary is not there yet, or left), a wait of ReconnectInterval and a new
// call, which resumes where the log ends. A Follow that returns because ctx ended
// ends the loop; any other return is logged (logger.Warn) and retried.
func (s *Server) followLoop(ctx context.Context, addr string) {
	s.logger.Info("replica: following", "primary", addr)
	interval := s.cfg.ReconnectInterval
	if interval == 0 {
		interval = DefaultReconnectInterval
	}
	for ctx.Err() == nil {
		err := replication.Follow(ctx, addr, s.log)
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

// ErrNoPrimaryAddress is returned by Follow when it is given no address.
var ErrNoPrimaryAddress = errors.New("server: no primary address")

// Follow makes the replica follow the primary whose replication address is addr,
// from now on, without a restart. It is how an operator points a replica at the
// primary that it has just chosen. It works on a replica that follows another
// primary and on a passive one that follows nobody.
//
//   - It returns ErrNoPrimaryAddress for an empty addr, and ErrNotReplica for a
//     server that is not a replica (a primary, or one that is being promoted or
//     that stops); nothing changes in both cases.
//   - When the replica follows addr already, it does nothing: the operator asks
//     again at every pass, and the connection must not be dropped each time.
//   - Otherwise followLoop on the old primary stops, and it is over when Follow
//     goes on: no record of the old primary is appended after Follow returns.
//     replayLoop is not touched: it keeps applying the log, which is the same up
//     to where the two primaries part. Then followLoop starts on addr, and Status
//     says that the replica follows addr.
//   - Called before Serve, it only records addr: Serve starts the loop on it.
//   - It is safe to call at any time, with Promote and Status in other goroutines.
//
// It returns as soon as the new loop is started, not when it is connected: the
// primary may not be there yet, followLoop waits for it.
func (s *Server) Follow(addr string) error {
	if addr == "" {
		return ErrNoPrimaryAddress
	}
	s.followMu.Lock()
	defer s.followMu.Unlock()
	if !s.replica.Load() || (s.replicaCtx != nil && s.replicaCtx.Err() != nil) {
		return ErrNotReplica
	}
	if addr == s.followAddr {
		return nil
	}
	s.stopFollowing()
	s.followAddr = addr
	if s.replicaCtx != nil {
		s.startFollowing(addr)
	}
	return nil
}

// stopFollowing stops the followLoop that runs, if one does, and waits until it has
// returned. The caller holds s.followMu. followLoop never takes it, so the wait
// cannot lock up.
func (s *Server) stopFollowing() {
	if s.followCancel == nil {
		return
	}
	s.followCancel()
	<-s.followDone
	s.followCancel, s.followDone = nil, nil
}

// startFollowing starts followLoop on addr, in a goroutine that s.replicaWG
// waits for (so that Promote and the end of Serve wait for it too), with a context
// of its own that stops it alone (stopFollowing) and that ends with
// s.replicaCtx. The caller holds s.followMu, s.replicaCtx is set and no followLoop
// runs.
func (s *Server) startFollowing(addr string) {
	ctx, cancel := context.WithCancel(s.replicaCtx)
	done := make(chan struct{})
	s.followCancel, s.followDone = cancel, done
	s.replicaWG.Add(1)
	go func() {
		defer close(done)
		defer cancel()
		defer s.replicaWG.Done()
		s.followLoop(ctx, addr)
	}()
}
