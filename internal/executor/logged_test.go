package executor

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// loggedExec is an executor on a database with a real write-ahead log, the pool
// connected to it, and a transaction manager.
type loggedExec struct {
	e    *Executor
	log  *wal.Log
	pool *countingLog // what the pool asked of the log
}

// countingLog is the log as the buffer pool sees it: it counts the flushes the
// pool asks for. The transactions use the real log, so they are not counted.
type countingLog struct {
	l *wal.Log
	n int
}

func (c *countingLog) Flush(upTo wal.LSN) error {
	c.n++
	return c.l.Flush(upTo)
}

func newLoggedExec(t *testing.T) *loggedExec {
	t.Helper()
	return newLoggedExecWithPool(t, 16)
}

func newLoggedExecWithPool(t *testing.T, poolSize int) *loggedExec {
	t.Helper()
	dm, err := disk.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	l, err := wal.Open(t.TempDir(), wal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pool := buffer.New(dm, poolSize)
	counting := &countingLog{l: l}
	pool.SetLog(counting)
	cat, err := catalog.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &loggedExec{e: New(cat, txn.NewManager(l, 1)), log: l, pool: counting}
}

// records returns the records that are in the files of the log, with their
// bodies. It does not flush: what the statements did not make durable by
// themselves is not there.
func (l *loggedExec) records(t *testing.T) ([]wal.Record, []wal.Body) {
	t.Helper()
	r, err := l.log.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var recs []wal.Record
	var bodies []wal.Body
	for r.Next() {
		rec := r.Record()
		b, err := wal.DecodeBody(rec)
		if err != nil {
			t.Fatalf("record at %d: %v", rec.LSN, err)
		}
		recs = append(recs, rec)
		bodies = append(bodies, b)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return recs, bodies
}

// kinds is the list of the types of the bodies, to compare a sequence of records
// without their content.
func kinds(bodies []wal.Body) []wal.Type {
	out := make([]wal.Type, len(bodies))
	for i, b := range bodies {
		out[i] = b.Type()
	}
	return out
}

func sameKinds(got, want []wal.Type) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestEveryWritingStatementIsACommittedTransaction : the records of a statement
// all have the same TxID, the last one is a Commit, and it is durable when
// Execute returns (it is in the files, nobody flushed the log).
func TestEveryWritingStatementIsACommittedTransaction(t *testing.T) {
	l := newLoggedExec(t)
	statements := []struct {
		name string
		stmt ast.Statement
		want []wal.Type
	}{
		{"create table", createUsers(), []wal.Type{wal.TypeCreateTable, wal.TypeInsert, wal.TypeCommit}},
		{"insert 2 rows", insertUsers(userRow(1, "alice", true), userRow(2, "bob", false)),
			[]wal.Type{wal.TypeInsert, wal.TypeInsert, wal.TypeCommit}},
		{"delete 1 row", &ast.DeleteStmt{Table: "users", Where: bin("=", col("id"), lit(int64(1)))},
			[]wal.Type{wal.TypeDelete, wal.TypeCommit}},
		{"update 1 row", &ast.UpdateStmt{Table: "users", Sets: []ast.Assignment{{Column: "name", Value: lit("robert")}}},
			[]wal.Type{wal.TypeInsert, wal.TypeDelete, wal.TypeCommit}},
	}
	seen := 0
	lastTxID := uint64(0)
	for _, s := range statements {
		if _, err := l.e.Execute(s.stmt); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		recs, bodies := l.records(t)
		if len(bodies) <= seen {
			t.Fatalf("%s: no record", s.name)
		}
		mine := bodies[seen:]
		if !sameKinds(kinds(mine), s.want) {
			t.Fatalf("%s: records %v, want %v", s.name, kinds(mine), s.want)
		}
		tx := recs[seen].TxID
		for _, r := range recs[seen:] {
			if r.TxID != tx {
				t.Errorf("%s: the records do not all belong to one transaction: %+v", s.name, recs[seen:])
				break
			}
		}
		if tx <= lastTxID {
			t.Errorf("%s: TxID %d, want more than the previous one %d", s.name, tx, lastTxID)
		}
		lastTxID = tx
		seen = len(recs)
		if got := l.log.FlushedLSN(); got != l.log.EndLSN() {
			t.Errorf("%s: FlushedLSN %d, EndLSN %d: the statement left records that are not durable", s.name, got, l.log.EndLSN())
		}
	}
}

// TestSelectWritesNothing : reading is not logged.
func TestSelectWritesNothing(t *testing.T) {
	l := newLoggedExec(t)
	mustExec(t, l.e, createUsers())
	mustExec(t, l.e, insertUsers(userRow(1, "alice", true)))
	before := l.log.EndLSN()
	res := mustExec(t, l.e, selectFrom("users", star()...))
	if len(res.Rows) != 1 {
		t.Fatalf("SELECT returned %d rows, want 1", len(res.Rows))
	}
	if got := l.log.EndLSN(); got != before {
		t.Errorf("the log grew from %d to %d for a SELECT", before, got)
	}
}

// TestStatementWithoutEffectWritesNothing : a DELETE that matches no row, an
// UPDATE that matches no row.
func TestStatementWithoutEffectWritesNothing(t *testing.T) {
	l := newLoggedExec(t)
	mustExec(t, l.e, createUsers())
	mustExec(t, l.e, insertUsers(userRow(1, "alice", true)))
	before := l.log.EndLSN()
	none := bin("=", col("id"), lit(int64(99)))
	mustExec(t, l.e, &ast.DeleteStmt{Table: "users", Where: none})
	mustExec(t, l.e, &ast.UpdateStmt{Table: "users", Sets: []ast.Assignment{{Column: "name", Value: lit("x")}}, Where: none})
	if got := l.log.EndLSN(); got != before {
		t.Errorf("the log grew from %d to %d for statements that change nothing", before, got)
	}
}

// TestFailedStatementWritesNothing : a statement that is refused before it
// writes anything leaves nothing in the log, not even an abort.
func TestFailedStatementWritesNothing(t *testing.T) {
	l := newLoggedExec(t)
	mustExec(t, l.e, createUsers())
	before := l.log.EndLSN()
	bad := []struct {
		name string
		stmt ast.Statement
		want error
	}{
		{"unknown table", insertUsersInto("nope"), catalog.ErrTableNotFound},
		{"type mismatch", insertUsers([]ast.Expr{lit("x"), lit("alice"), lit(true)}), ErrTypeMismatch},
		{"second row is wrong", insertUsers(userRow(1, "a", true), []ast.Expr{lit("x"), lit("b"), lit(true)}), ErrTypeMismatch},
		{"table exists", createUsers(), catalog.ErrTableExists},
		{"unsupported", nil, ErrUnsupported},
	}
	for _, b := range bad {
		if _, err := l.e.Execute(b.stmt); !errors.Is(err, b.want) {
			t.Errorf("%s: err = %v, want %v", b.name, err, b.want)
		}
	}
	if got := l.log.EndLSN(); got != before {
		t.Errorf("the log grew from %d to %d for statements that failed before writing", before, got)
	}
}

func insertUsersInto(table string) *ast.InsertStmt {
	return &ast.InsertStmt{Table: table, Rows: [][]ast.Expr{userRow(1, "a", true)}}
}

// failingLog is a txn.Log whose Append fails at the failAt-th call, and whose
// Flush fails if flushErr is set. It keeps what was appended.
type failingLog struct {
	appended []wal.Record
	n        int
	failAt   int
	flushErr error
}

var errBoom = errors.New("boom")

func (l *failingLog) Append(r wal.Record) (wal.LSN, error) {
	l.n++
	if l.n == l.failAt {
		return wal.InvalidLSN, errBoom
	}
	l.appended = append(l.appended, r)
	return wal.LSN(8 * l.n), nil
}

func (l *failingLog) Flush(wal.LSN) error { return l.flushErr }

func execOnFake(t *testing.T, l *failingLog) *Executor {
	t.Helper()
	dm, err := disk.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	cat, err := catalog.Open(buffer.New(dm, 16))
	if err != nil {
		t.Fatal(err)
	}
	e := New(cat, txn.NewManager(l, 1))
	return e
}

// TestFailedStatementIsAborted : a statement that fails after it wrote records
// ends with an Abort, never a Commit, and the error is the one of the statement.
func TestFailedStatementIsAborted(t *testing.T) {
	l := &failingLog{}
	e := execOnFake(t, l)
	mustExec(t, e, createUsers())
	l.appended = nil
	l.n = 0
	l.failAt = 3 // the third record of the statement: the second insert of three succeeded

	_, err := e.Execute(insertUsers(userRow(1, "a", true), userRow(2, "b", true), userRow(3, "c", true)))
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want the error of the log", err)
	}
	var got []wal.Type
	for _, r := range l.appended {
		got = append(got, r.Type)
		if r.TxID != l.appended[0].TxID {
			t.Errorf("the records do not all belong to one transaction: %+v", l.appended)
		}
	}
	want := []wal.Type{wal.TypeInsert, wal.TypeInsert, wal.TypeAbort}
	if !sameKinds(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}
}

// TestCommitFailureIsAnError : if the commit cannot be made durable, the
// statement did not succeed.
func TestCommitFailureIsAnError(t *testing.T) {
	l := &failingLog{}
	e := execOnFake(t, l)
	mustExec(t, e, createUsers())
	l.flushErr = errBoom
	if _, err := e.Execute(insertUsers(userRow(1, "a", true))); !errors.Is(err, errBoom) {
		t.Errorf("err = %v, want the error of the flush", err)
	}
}

// TestTransactionsAreDistinct : two statements, two transactions.
func TestTransactionsAreDistinct(t *testing.T) {
	l := newLoggedExec(t)
	mustExec(t, l.e, createUsers())
	mustExec(t, l.e, insertUsers(userRow(1, "a", true)))
	mustExec(t, l.e, insertUsers(userRow(2, "b", true)))
	recs, _ := l.records(t)
	ids := map[uint64]int{}
	for _, r := range recs {
		ids[r.TxID]++
	}
	if len(ids) != 3 {
		t.Errorf("%d transactions in the log, want 3: %v", len(ids), ids)
	}
}

// TestPagesWaitForTheLog : a statement that fills more pages than the pool holds
// makes it evict pages that the statement changed and that are not committed
// yet. The pool must ask the log before it writes them, and the data is intact.
func TestPagesWaitForTheLog(t *testing.T) {
	l := newLoggedExecWithPool(t, 4)
	mustExec(t, l.e, createUsers())
	name := strings.Repeat("x", 1000)
	var rows [][]ast.Expr
	for i := int64(0); i < 200; i++ {
		rows = append(rows, userRow(i, name, true))
	}
	before := l.pool.n
	mustExec(t, l.e, insertUsers(rows...))
	if l.pool.n == before {
		t.Error("the pool wrote pages of the statement without asking the log")
	}
	res := mustExec(t, l.e, selectFrom("users", star()...))
	if len(res.Rows) != 200 {
		t.Errorf("SELECT returned %d rows, want 200", len(res.Rows))
	}
}
