// Package server accepts client connections and dispatches SQL queries.
//
// For now it speaks a simple line-based text protocol (one SQL statement per
// line, one response line). The goal is to replace it later with the
// PostgreSQL wire protocol (v3) so that psql and standard drivers can connect.
package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/executor"
	"github.com/marwanettahery/MoneDB/internal/recovery"
	"github.com/marwanettahery/MoneDB/internal/replication"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/sql/parser"
	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

const (
	// dbFileName is the name of the database file inside Config.DataDir.
	dbFileName = "monedb.db"
	// walDirName is the name of the directory of the write-ahead log inside
	// Config.DataDir.
	walDirName = "wal"
	// poolSize is the number of pages kept in memory by the buffer pool.
	poolSize = 64
)

// Config holds the server settings.
type Config struct {
	Addr    string
	DataDir string

	// CheckpointInterval is the time between two automatic checkpoints, taken
	// while the server serves (see checkpointLoop). Zero, the default, takes
	// none: only Checkpoint does.
	CheckpointInterval time.Duration

	// ReplicationAddr is the TCP address on which the server sends its log to the
	// replicas (replication.Serve). It is bound by New, so that a bad address is
	// an error at the start and "127.0.0.1:0" can be resolved (ReplicationAddr).
	// Empty, the default, means no replica can connect.
	ReplicationAddr string

	// ReplicaOf is the replication address of the primary that this server
	// follows. Empty, the default, makes a primary. Set, the server is a replica
	// (see replica.go): read-only, with the log and the pages of the primary.
	ReplicaOf string

	// Passive makes the server wait for orders instead of choosing its role: a
	// replica that follows nobody. It is read-only and applies its own log to its
	// pages, but it opens no connection to any primary. Promote makes a primary of
	// it. A server with ReplicaOf is a replica already: Passive adds nothing to it.
	Passive bool

	// ReconnectInterval is the time a replica waits before it connects again to
	// its primary after it lost it. Zero means DefaultReconnectInterval.
	ReconnectInterval time.Duration
}

// Server is a MoneDB TCP server. It owns the database: the file on disk, the
// buffer pool, the catalog (inside the executor) and the executor itself.
type Server struct {
	cfg    Config
	logger *slog.Logger

	disk *disk.Manager
	pool *buffer.Pool
	log  *wal.Log
	txns *txn.Manager
	exec *executor.Executor

	// mu serializes the statements: the heap files are not safe for
	// concurrent use, so two clients must never execute at the same time.
	mu sync.Mutex

	// replLn is the listener of the replicas, nil without Config.ReplicationAddr.
	replLn net.Listener
	// replica is true as long as the server is a replica (see replica.go).
	replica atomic.Bool
	// replicaCancel stops followLoop and replayLoop; Serve sets it.
	replicaCancel context.CancelFunc
	// replicaWG waits for those two loops.
	replicaWG sync.WaitGroup

	// fenced is true once Fence was called: the server refuses every statement but
	// a SELECT, takes no checkpoint and cannot be promoted. It is set under s.mu, so
	// that no statement runs when it is set, and it is never cleared: a fenced server
	// is replaced by a passive one, not brought back (see Fence).
	fenced atomic.Bool

	// followMu guards replicaCtx and the fields below, and the start and the stop
	// of followLoop. It is never held while s.mu is taken.
	followMu sync.Mutex
	// replicaCtx is the context of the loops of a replica (the one that
	// replicaCancel ends); Serve sets it, and it is nil until then.
	replicaCtx context.Context
	// followAddr is the replication address of the primary that the replica
	// follows, empty when it follows nobody. New sets it from Config.ReplicaOf;
	// Follow changes it.
	followAddr string
	// followCancel stops the followLoop that runs, and is nil when none does;
	// followDone is closed when that loop has returned.
	followCancel context.CancelFunc
	followDone   chan struct{}
}

// New opens the database stored in cfg.DataDir and returns a server for it.
//
// It opens the file <DataDir>/monedb.db with disk.Open (created if it does not
// exist), wraps it in a buffer pool of poolSize pages, opens the catalog on
// that pool and builds the executor. On any error, what it already opened is
// closed before the error is returned.
//
// It also opens the write-ahead log, in the directory <DataDir>/wal (wal.Open),
// and connects it to the database:
//
//   - the pool writes the log before the pages (SetLog);
//   - the log is replayed before anything reads a page (recovery.Recover): the
//     pages that a crash left behind the log are brought up to date, and the
//     catalog is opened on the result. This is also what happens after a clean
//     stop, where it finds nothing to do;
//   - the transactions get ids that no record of the log has (the NextTxID that
//     the recovery found, then txn.NewManager), so that they stay unique after a
//     restart;
//   - the executor runs every statement in a transaction (executor.New with the
//     manager).
//
// Two settings change what New does (see replica.go):
//
//   - With Config.ReplicationAddr it also binds that address (net.Listen) for the
//     replicas, and closes what it opened if that fails; Serve then serves the
//     replicas on it, and Close closes it.
//   - With Config.ReplicaOf the server is a replica: no recovery.Recover (the log
//     must stay the primary's) and so no transaction manager, and an executor
//     without one; the catalog is opened on the pages as they are.
//   - With Config.Passive the server is a replica too, in the same way, that
//     follows nobody (see Serve).
func New(cfg Config, logger *slog.Logger) (*Server, error) {
	dm, err := disk.Open(filepath.Join(cfg.DataDir, dbFileName))
	if err != nil {
		return nil, err
	}
	l, err := wal.Open(filepath.Join(cfg.DataDir, walDirName), wal.Options{})
	if err != nil {
		_ = dm.Close()
		return nil, err
	}
	pool := buffer.New(dm, poolSize)
	pool.SetLog(l)
	isReplica := cfg.ReplicaOf != "" || cfg.Passive
	// A replica must not recover: the undo would write in its log, which has to
	// stay the primary's. It has no transaction manager either (see replica.go).
	var txnManager *txn.Manager
	if !isReplica {
		// The pages are repaired from the log before anything reads them.
		stats, err := recovery.Recover(l, pool)
		if err != nil {
			_ = dm.Close() // the file is open: do not leak it
			_ = l.Close()
			return nil, fmt.Errorf("recovery: %w", err)
		}
		logger.Info("recovery done",
			"records", stats.Records,
			"redone", stats.Redone,
			"skipped", stats.Skipped,
			"committed", stats.Committed,
			"losers", stats.Losers,
			"undone", stats.Undone)
		txnManager = txn.NewManager(l, stats.NextTxID)
	}
	cat, err := catalog.Open(pool)
	if err != nil {
		_ = dm.Close() // the file is open: do not leak it
		_ = l.Close()
		return nil, err
	}
	s := &Server{
		cfg:    cfg,
		logger: logger,
		disk:   dm,
		pool:   pool,
		log:    l,
		txns:   txnManager,
		exec:   executor.New(cat, txnManager),

		followAddr: cfg.ReplicaOf,
	}
	s.replica.Store(isReplica)
	if cfg.ReplicationAddr != "" {
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp", cfg.ReplicationAddr)
		if err != nil {
			_ = dm.Close()
			_ = l.Close()
			return nil, fmt.Errorf("listen for replicas on %s: %w", cfg.ReplicationAddr, err)
		}
		s.replLn = ln
	}
	return s, nil
}

// Checkpoint takes a checkpoint of the database (recovery.Checkpoint): the next
// start reads the log from there, and not from its beginning. It waits for the
// statement that runs, if any, and holds the lock of the statements while it
// works, so that no statement changes a page or writes in the log in the
// meantime. The statements that arrive wait for it.
//
// It returns the error of the checkpoint. The database is the same after an
// error: nothing is lost, the previous checkpoint (if any) is still the last. A
// fenced server takes none (ErrFenced): a checkpoint writes in the log.
func (s *Server) Checkpoint() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fenced.Load() {
		return ErrFenced
	}
	_, err := recovery.Checkpoint(s.log, s.pool, s.txns)
	return err
}

// Close makes the database durable and releases it: it writes every dirty page
// of the buffer pool to disk (FlushAll), then closes the file, then the log
// (after the pages: FlushAll may have to flush the log first). It must be
// called once, after ListenAndServe has returned. It also closes the listener of
// the replicas, if Serve did not.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	flushErr := s.pool.FlushAll()
	closeErr := s.disk.Close()
	logErr := s.log.Close()
	if s.replLn != nil {
		_ = s.replLn.Close()
	}
	return errors.Join(flushErr, closeErr, logErr)
}

// ListenAndServe listens on cfg.Addr (TCP) and serves the connections until ctx
// is canceled. The listening itself uses ctx (net.ListenConfig.Listen); if it
// fails the error is wrapped as "listen <addr>: <err>". Once listening, it logs
// the address actually bound (useful with port 0) and hands over to Serve.
func (s *Server) ListenAndServe(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.Addr, err)
	}
	s.logger.Info("MoneDB listening", "addr", ln.Addr().String(), "data", s.cfg.DataDir)
	return s.Serve(ctx, ln)
}

// Serve accepts the connections of ln, one goroutine per client running handle,
// until ctx is canceled. It owns ln and always closes it.
//
//   - When ctx is canceled, Accept must stop: close ln from a goroutine that
//     waits for ctx.Done(), or use context.AfterFunc.
//   - Serve returns nil on a cancellation (or when ln was closed, errors.Is
//     net.ErrClosed), and only after every handler has returned: use a
//     sync.WaitGroup (Add before starting the goroutine, Done when it ends).
//   - Any other Accept error is logged and the loop goes on.
//   - Besides the clients, Serve runs, each in a goroutine that it waits for before
//     it returns: checkpointLoop; replication.Serve on the listener of the
//     replicas, when there is one; and, for a replica, followLoop and replayLoop
//     (with a context of their own, that ctx ends and that Promote cancels).
//     followLoop only runs when there is a primary to follow (s.followAddr, which
//     is Config.ReplicaOf until Follow changes it): a passive server runs
//     replayLoop alone, and opens no connection. Serve sets s.replicaCtx, and
//     starts followLoop with startFollowing, under s.followMu: Follow does the
//     same later, and a Follow that came before Serve has already set the address.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	// When ctx is canceled, close the listener: this unblocks Accept below.
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() { _ = ln.Close() }() // Serve owns ln, whatever the way out

	// Deferred calls run in reverse order: the listener is closed first, then
	// Wait blocks until every handler is over.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.checkpointLoop(ctx)
	}()
	if s.replLn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := replication.Serve(ctx, s.replLn, s.log, s.logger)
			if err != nil {
				s.logger.Warn("replication: serve replicas", "err", err)
			}
		}()
	}
	if s.replica.Load() {
		rctx, cancel := context.WithCancel(ctx)
		s.replicaCancel = cancel
		defer s.replicaWG.Wait()
		defer cancel()
		s.followMu.Lock()
		s.replicaCtx = rctx
		if s.followAddr != "" {
			s.startFollowing(s.followAddr)
		}
		s.followMu.Unlock()

		s.replicaWG.Add(1)
		go func() {
			defer s.replicaWG.Done()
			s.replayLoop(rctx)
		}()
	}
	for {
		conn, err := ln.Accept() // blocks until a client connects
		if err != nil {
			// A wanted stop (ctx canceled, or listener closed): not an error.
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// Anything else: log it and keep serving.
			s.logger.Warn("accept failed", "err", err)
			continue
		}
		wg.Add(1) // before the go statement, never inside it
		go func() {
			defer wg.Done()
			s.handle(ctx, conn)
		}()
	}
}

// handle serves one client until it leaves or ctx is canceled: read one query
// per line (bufio.Scanner), run it with execute and write the response
// followed by an empty line. conn is always closed when handle returns.
//
//   - A client blocked in Scan must be unblocked when ctx is canceled: close
//     conn when ctx is done.
//   - No goroutine may outlive the connection: if you start one for that, it
//     must stop as soon as handle returns, even if ctx is still alive
//     (context.AfterFunc and its stop function do exactly that).
//   - A failed write ends the connection.
func (s *Server) handle(ctx context.Context, conn net.Conn) {
	// A response can span several lines (a SELECT), so it is followed by an
	// empty line that tells the client it is over:
	//   fmt.Fprintf(conn, "%s\n\n", resp)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop() // Cancel the promise
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		query := scanner.Text() // le separateur par defaut qui est \n
		if _, err := fmt.Fprintf(conn, "%s\n\n", s.execute(query)); err != nil {
			return
		}
	}
}

// execute runs one SQL statement and returns the text to send back to the
// client, without trailing newline. It parses the query, runs it with the
// executor (one statement at a time, under s.mu) and formats the outcome with
// formatResult. Any error, from the parser or the executor, becomes the single
// line "ERROR: <message>"; execute itself never fails.
//
// Two things come before the usual path (see replica.go):
//
//   - The line PROMOTE (any case, spaces around) is the command that promotes a
//     replica: it answers "PROMOTED", or the error of Promote. It runs before s.mu
//     is taken, because Promote waits for the loops that take it.
//   - On a replica, under s.mu: anything but a SELECT is refused with "ERROR:
//     read-only replica: only SELECT is allowed", and a SELECT runs on a catalog
//     opened again from the pages (the executor is replaced).
//   - On a fenced server (see Fence), under s.mu: anything but a SELECT is refused
//     with "ERROR: fenced: only SELECT is allowed". A SELECT leaves nothing in the
//     log, so the log of a fenced server does not move.
func (s *Server) execute(query string) string {
	if strings.EqualFold(strings.TrimSpace(query), "PROMOTE") {
		if err := s.Promote(); err != nil {
			return "ERROR: " + err.Error()
		}
		return "PROMOTED"
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	stmt, err := parser.Parse(query)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	if s.fenced.Load() {
		if _, ok := stmt.(*ast.SelectStmt); !ok {
			return "ERROR: fenced: only SELECT is allowed"
		}
	}
	if s.replica.Load() {
		if _, ok := stmt.(*ast.SelectStmt); !ok {
			return "ERROR: read-only replica: only SELECT is allowed"
		}
		cat, err := catalog.Open(s.pool)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		s.exec = executor.New(cat, nil)
	}
	res, err := s.exec.Execute(stmt)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	return formatResult(stmt, res)

}

// formatResult turns the result of stmt into the text shown to the client.
//
//   - CREATE TABLE gives "CREATE TABLE".
//
//   - INSERT gives "INSERT <n>", n being res.Affected.
//
//   - DELETE gives "DELETE <n>", n being res.Affected ("DELETE 0" when no row matched).
//
//   - UPDATE gives "UPDATE <n>", n being res.Affected.
//
//   - SELECT gives a table in the style of psql, columns padded to the width of
//     their widest cell (header included), the last column not padded:
//
//     id | name
//     ----+-------
//     1  | alice
//     2  | bob
//     (2 rows)
//
// Every line of the table starts with a space (so none is ever empty), the
// separator line is made of '-' (width+2 per column) joined by '+', and the
// footer is "(1 row)" or "(n rows)", "(0 rows)" included. Values are displayed
// with types.Value.String, so NULL shows as NULL.
func formatResult(stmt ast.Statement, res *executor.Result) string {
	switch stmt.(type) {
	case *ast.UpdateStmt:
		return "UPDATE " + strconv.Itoa(res.Affected)
	case *ast.DeleteStmt:
		return "DELETE " + strconv.Itoa(res.Affected)
	case *ast.CreateTableStmt:
		return "CREATE TABLE"
	case *ast.InsertStmt:
		return "INSERT " + strconv.Itoa(res.Affected)
	}

	// SELECT: first turn every cell into text, and find the width of each column.
	widths := make([]int, len(res.Columns))
	for i, name := range res.Columns {
		widths[i] = len(name)
	}
	cells := make([][]string, len(res.Rows))
	for r, row := range res.Rows {
		cells[r] = make([]string, len(row))
		for c, v := range row {
			cells[r][c] = v.String()
			widths[c] = max(widths[c], len(cells[r][c]))
		}
	}

	// line renders one line of the table: every cell but the last is padded.
	line := func(values []string) string {
		parts := make([]string, len(values))
		for i, v := range values {
			if i < len(values)-1 {
				v += strings.Repeat(" ", widths[i]-len(v))
			}
			parts[i] = v
		}
		return " " + strings.Join(parts, " | ")
	}

	separators := make([]string, len(widths))
	for i, w := range widths {
		separators[i] = strings.Repeat("-", w+2)
	}

	lines := []string{line(res.Columns), strings.Join(separators, "+")}
	for _, row := range cells {
		lines = append(lines, line(row))
	}
	if len(cells) == 1 {
		lines = append(lines, "(1 row)")
	} else {
		lines = append(lines, "("+strconv.Itoa(len(cells))+" rows)")
	}
	return strings.Join(lines, "\n")
}
