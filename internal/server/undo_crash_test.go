package server

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// startLoser leaves in s a transaction that changes the table `users` and is
// never committed: the situation of a statement that the crash interrupts. The
// engine writes a whole statement or nothing, so the test writes the changes
// itself, through the heap file of the table and a transaction of its own: it
// inserts two copies of a row, deletes that row, and makes the log durable (what
// the pool does before it writes a page). It is the real engine path, not
// hand-made records.
func startLoser(t *testing.T, s *Server) {
	t.Helper()
	cat, err := catalog.Open(s.pool)
	if err != nil {
		t.Fatal(err)
	}
	table, err := cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	f := table.Heap()
	it := f.Scan()
	if !it.Next() {
		t.Fatal("the table is empty")
	}
	rid, tuple := it.Tuple()
	tuple = append([]byte(nil), tuple...)
	it.Close()
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}

	tx := txn.NewManager(s.log, 1000).Begin()
	for i := 0; i < 2; i++ {
		if _, err := f.Insert(tx, tuple); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Delete(tx, rid); err != nil {
		t.Fatal(err)
	}
	if err := s.log.Flush(s.log.EndLSN()); err != nil {
		t.Fatal(err)
	}
}

// compensations counts the compensation records of the log of dir.
func compensations(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	for _, rec := range readWAL(t, dir) {
		if rec.Type == wal.TypeUndoInsert || rec.Type == wal.TypeUndoDelete {
			n++
		}
	}
	return n
}

// wantUsers checks that the table users is the one that three INSERTs made.
func wantUsers(t *testing.T, s *Server) {
	t.Helper()
	resp := run(t, s, "SELECT * FROM users")
	for _, want := range []string{"alice", "bob", "carol", "(3 rows)"} {
		if !strings.Contains(resp, want) {
			t.Errorf("SELECT = %q, which lacks %q", resp, want)
		}
	}
}

// TestARunningStatementIsRolledBackAfterACrash : a transaction without a Commit
// is in the log when the server dies. Redo repeats its changes, undo takes them
// back: the table is what the committed statements made it, the deleted row
// included.
func TestARunningStatementIsRolledBackAfterACrash(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	startLoser(t, s)
	// no Close

	s2 := crash(t, dir)
	wantUsers(t, s2)
	if n := compensations(t, dir); n != 3 {
		t.Errorf("%d compensation records in the log, want 3 (two inserts and a delete undone)", n)
	}
	// the database works after the recovery
	run(t, s2, "INSERT INTO users VALUES (4, 'dave')")
	if n := rows(t, s2, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows, want 4", n)
	}
}

// TestTheUndoIsDoneOnce : a second crash, right after the recovery, finds the
// transaction rolled back: the table is the same, and the log has no new
// compensation record.
func TestTheUndoIsDoneOnce(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	startLoser(t, s)

	_ = crash(t, dir) // recovers, then dies without a word
	first := compensations(t, dir)
	s3 := crash(t, dir)
	wantUsers(t, s3)
	if got := compensations(t, dir); got != first || first != 3 {
		t.Errorf("compensation records: %d after the first recovery, %d after the second, want 3 and 3", first, got)
	}
}

// TestTheUndoSurvivesTheLossOfTheDataFile : the log alone brings the committed
// table back, and the rolled back transaction stays rolled back.
func TestTheUndoSurvivesTheLossOfTheDataFile(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	startLoser(t, s)
	_ = crash(t, dir) // the first recovery, with its compensation records
	if err := os.Remove(dir + "/" + dbFileName); err != nil {
		t.Fatal(err)
	}
	s3 := open(t, dir)
	wantUsers(t, s3)
}

// --- a real kill -9 -----------------------------------------------------------------

// TestCrashHelperWithALoser is not a test: it is the process that the next test
// kills, after it left a transaction running.
func TestCrashHelperWithALoser(t *testing.T) {
	dir := os.Getenv(crashDirEnv)
	if dir == "" {
		t.Skip("helper of TestKillNineWithARunningTransaction")
	}
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		fmt.Println("new:", err)
		os.Exit(2)
	}
	for _, q := range []string{
		"CREATE TABLE users (id INT, name TEXT)",
		"INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')",
	} {
		if resp := s.execute(q); strings.HasPrefix(resp, "ERROR") {
			fmt.Println("statement failed:", q, resp)
			os.Exit(3)
		}
		fmt.Println("done:", q)
	}
	startLoser(t, s)
	fmt.Println("done: a transaction is running")
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {} // the signal cannot be caught: this is never reached
}

// TestKillNineWithARunningTransaction : a process dies of SIGKILL in the middle of
// a transaction. The next process finds only what was committed.
func TestKillNineWithARunningTransaction(t *testing.T) {
	if os.Getenv(crashDirEnv) != "" {
		t.Skip("running as the helper")
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperWithALoser$", "-test.v")
	cmd.Env = append(os.Environ(), crashDirEnv+"="+dir)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("the helper was not killed: err = %v\n%s", err, out.String())
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the helper did not die of SIGKILL: %v\n%s", err, out.String())
	}
	if got := strings.Count(out.String(), "done:"); got != 3 {
		t.Fatalf("the helper did %d things before it died, want 3\n%s", got, out.String())
	}

	s := open(t, dir)
	wantUsers(t, s)
}
