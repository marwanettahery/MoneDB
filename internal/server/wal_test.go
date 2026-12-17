package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// readWAL opens the log of the database in dir (the server must be closed) and
// returns its records.
func readWAL(t *testing.T, dir string) []wal.Record {
	t.Helper()
	l, err := wal.Open(filepath.Join(dir, walDirName), wal.Options{})
	if err != nil {
		t.Fatalf("the log of %s does not open: %v", dir, err)
	}
	defer func() { _ = l.Close() }()
	r, err := l.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var recs []wal.Record
	for r.Next() {
		recs = append(recs, r.Record())
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return recs
}

// TestNewCreatesTheLog : the log is a directory of the data directory.
func TestNewCreatesTheLog(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, walDirName))
	if err != nil || !info.IsDir() {
		t.Fatalf("the log directory: %v", err)
	}
}

// TestStatementsAreLogged : what a client does is in the log, as committed
// transactions, durable as soon as the statement answered (the server is not
// even closed in between: the log is read once the test closes it, but the
// records were flushed by the commits).
func TestStatementsAreLogged(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob')")
	run(t, s, "SELECT * FROM users")
	run(t, s, "DELETE FROM users WHERE id = 1")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	recs := readWAL(t, dir)
	count := map[wal.Type]int{}
	for _, r := range recs {
		count[r.Type]++
	}
	want := map[wal.Type]int{
		wal.TypeCreateTable: 1,
		wal.TypeInsert:      3, // the description of the table, and two rows
		wal.TypeDelete:      1,
		wal.TypeCommit:      3, // the SELECT has no transaction to commit
	}
	for typ, n := range want {
		if count[typ] != n {
			t.Errorf("%d records of type %d, want %d (all: %v)", count[typ], typ, n, count)
		}
	}
	if count[wal.TypeAbort] != 0 {
		t.Errorf("%d Abort, want none", count[wal.TypeAbort])
	}
}

// TestFailedStatementLeavesNoTrace : an error answered to the client does not
// put anything in the log.
func TestFailedStatementLeavesNoTrace(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if resp := s.execute("INSERT INTO nope VALUES (1)"); resp != "ERROR: catalog: table not found" {
		t.Fatalf("response = %q", resp)
	}
	if resp := s.execute("this is not sql"); !strings.HasPrefix(resp, "ERROR") {
		t.Fatalf("response = %q", resp)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if recs := readWAL(t, dir); len(recs) != 0 {
		t.Errorf("%d records, want none: %+v", len(recs), recs)
	}
}

// TestTransactionIDsSurviveARestart : after a restart, the transactions do not
// get the ids of the first run, which are in the log.
func TestTransactionIDsSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice')")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	firstRun := readWAL(t, dir)
	var maxTx uint64
	for _, r := range firstRun {
		maxTx = max(maxTx, r.TxID)
	}
	if maxTx == 0 {
		t.Fatal("no transaction in the log of the first run")
	}

	s2, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatalf("New after a restart: %v", err)
	}
	run(t, s2, "INSERT INTO users VALUES (2, 'bob')")
	if resp := run(t, s2, "SELECT * FROM users"); resp == "" {
		t.Error("empty response")
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}

	all := readWAL(t, dir)
	if len(all) <= len(firstRun) {
		t.Fatalf("%d records, the second run added none", len(all))
	}
	for _, r := range all[len(firstRun):] {
		if r.TxID <= maxTx {
			t.Errorf("record of the second run has the TxID %d, which the first run used (largest %d)", r.TxID, maxTx)
		}
	}
	for i, r := range firstRun {
		if all[i].LSN != r.LSN || all[i].TxID != r.TxID {
			t.Fatalf("record %d of the first run changed: %+v, now %+v", i, r, all[i])
		}
	}
}

// TestDataAndLogSurviveARestart : the rows of the first run are still there
// after a restart, and the log does not stand in the way of the reopening.
func TestDataAndLogSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice')")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	if resp := run(t, s2, "SELECT * FROM users"); !contains(resp, "alice") {
		t.Errorf("response = %q, want the row of alice", resp)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// TestCloseClosesTheLog : after Close, the log is closed too (its files are
// released, and nothing can be written to it).
func TestCloseClosesTheLog(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir()}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if s.log == nil {
		t.Fatal("the server has no log")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.log.Flush(s.log.EndLSN()); !errors.Is(err, wal.ErrClosed) {
		t.Errorf("Flush on the log after Close: err = %v, want ErrClosed", err)
	}
}

// TestThePoolWaitsForTheLog : the pool of the server is connected to its log. A
// page whose record is still in the buffer of the log makes the log durable when
// it is written.
func TestThePoolWaitsForTheLog(t *testing.T) {
	s := open(t, t.TempDir())
	if s.log == nil {
		t.Fatal("the server has no log")
	}
	lsn, err := s.log.Append(wal.NewRecord(1, wal.InvalidLSN, wal.Insert{RelID: 1, Page: 0, Slot: 0, Tuple: []byte("x")}))
	if err != nil {
		t.Fatal(err)
	}
	if s.log.FlushedLSN() > lsn {
		t.Fatal("the record is already durable: the test proves nothing")
	}
	pg, err := s.pool.FetchPage(0)
	if err != nil {
		t.Fatal(err)
	}
	pg.SetLSN(uint64(lsn))
	if err := s.pool.Unpin(0, true); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.FlushPage(0); err != nil {
		t.Fatal(err)
	}
	if s.log.FlushedLSN() <= lsn {
		t.Errorf("FlushedLSN = %d: the page was written before the record at %d was durable", s.log.FlushedLSN(), lsn)
	}
}
