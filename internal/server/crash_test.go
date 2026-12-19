//go:build unix

package server

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// crash is a kill -9 of a server that is in this process: the server is
// abandoned as it is. Nothing is flushed, Close is not called, the pages that the
// pool holds are lost, and so is whatever the log had in memory.
func crash(t *testing.T, dir string) *Server {
	t.Helper()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatalf("New(%q): %v", dir, err)
	}
	return s
}

func rows(t *testing.T, s *Server, query string) int {
	t.Helper()
	resp := run(t, s, query)
	if strings.Contains(resp, "(0 rows)") {
		return 0
	}
	var n int
	for _, line := range strings.Split(resp, "\n") {
		if strings.HasPrefix(line, "(") && strings.HasSuffix(line, ")") {
			if _, err := fmt.Sscanf(line, "(%d row", &n); err != nil {
				t.Fatalf("footer %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("no row count in %q", resp)
	return 0
}

// TestCommittedStatementsSurviveACrash : the data file knows nothing about the
// statements (the pages never left the pool), the log has them. After the restart
// the database is what the clients were told.
func TestCommittedStatementsSurviveACrash(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	run(t, s, "DELETE FROM users WHERE id = 2")
	run(t, s, "UPDATE users SET name = 'caroline' WHERE id = 3")
	run(t, s, "CREATE TABLE logs (msg TEXT)")
	// no Close

	s2 := open(t, dir)
	resp := run(t, s2, "SELECT * FROM users")
	for _, want := range []string{"alice", "caroline", "(2 rows)"} {
		if !strings.Contains(resp, want) {
			t.Errorf("response %q does not contain %q", resp, want)
		}
	}
	if strings.Contains(resp, "bob") || strings.Contains(resp, "carol ") {
		t.Errorf("response %q has a row that was deleted or replaced", resp)
	}
	if n := rows(t, s2, "SELECT * FROM logs"); n != 0 {
		t.Errorf("logs has %d rows, want 0", n)
	}
	// the database works after the recovery
	run(t, s2, "INSERT INTO users VALUES (4, 'dave')")
	if n := rows(t, s2, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows, want 3", n)
	}
}

// TestTheLogAloneIsEnough : the data file is lost, the database is rebuilt from the
// log, tables included.
func TestTheLogAloneIsEnough(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	run(t, s, "CREATE TABLE a (id INT, name TEXT)")
	run(t, s, "CREATE TABLE b (x INT)")
	run(t, s, "INSERT INTO a VALUES (1, 'one'), (2, 'two')")
	run(t, s, "INSERT INTO b VALUES (10), (20), (30)")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, dbFileName)); err != nil {
		t.Fatal(err)
	}

	s2 := open(t, dir)
	if n := rows(t, s2, "SELECT * FROM a"); n != 2 {
		t.Errorf("a has %d rows, want 2", n)
	}
	if n := rows(t, s2, "SELECT * FROM b"); n != 3 {
		t.Errorf("b has %d rows, want 3", n)
	}
	// a new table does not take the id or the page of an old one
	run(t, s2, "CREATE TABLE c (y INT)")
	run(t, s2, "INSERT INTO c VALUES (7)")
	if n := rows(t, s2, "SELECT * FROM a"); n != 2 {
		t.Errorf("a has %d rows after a table was created, want 2", n)
	}
	if n := rows(t, s2, "SELECT * FROM c"); n != 1 {
		t.Errorf("c has %d rows, want 1", n)
	}
}

// TestTruncatedDataFile : the end of the data file is lost (allocations that were
// not synced): pages are missing, and tables point to them.
func TestTruncatedDataFile(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	run(t, s, "CREATE TABLE a (id INT)")
	run(t, s, "CREATE TABLE b (id INT)")
	run(t, s, "INSERT INTO a VALUES (1), (2)")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, dbFileName), page.Size); err != nil { // page 0 only
		t.Fatal(err)
	}
	s2 := open(t, dir)
	if n := rows(t, s2, "SELECT * FROM a"); n != 2 {
		t.Errorf("a has %d rows, want 2", n)
	}
	if n := rows(t, s2, "SELECT * FROM b"); n != 0 {
		t.Errorf("b has %d rows, want 0 (and the table must exist)", n)
	}
}

// TestCrashWithEvictedPages : a table bigger than the pool. Some pages were written
// during the statements (the pool needed room), some were not: the data file is a
// mixture of old and recent pages, and recovery has to tell them apart.
func TestCrashWithEvictedPages(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE big (id INT, payload TEXT)")
	payload := strings.Repeat("x", 1000)
	const statements, perStatement = 40, 10 // 400 rows of 1000 bytes: 50 pages... and more with the chain
	id := 0
	for i := 0; i < statements; i++ {
		var values []string
		for j := 0; j < perStatement; j++ {
			values = append(values, fmt.Sprintf("(%d, '%s')", id, payload))
			id++
		}
		run(t, s, "INSERT INTO big VALUES "+strings.Join(values, ", "))
	}
	run(t, s, "DELETE FROM big WHERE id < 25")
	if got := s.pool.NumPages(); got < 20 {
		t.Fatalf("the table takes %d pages: not enough to be a test", got)
	}

	s2 := open(t, dir)
	want := statements*perStatement - 25
	if n := rows(t, s2, "SELECT * FROM big"); n != want {
		t.Errorf("big has %d rows after the crash, want %d", n, want)
	}
}

// TestRecoveryCanBeRepeated : the server crashes again right after it started,
// before it did anything. The second recovery finds what the first one left.
func TestRecoveryCanBeRepeated(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE t (a INT)")
	run(t, s, "INSERT INTO t VALUES (1), (2), (3)")

	s2 := crash(t, dir) // recovers, then is abandoned too
	if n := rows(t, s2, "SELECT * FROM t"); n != 3 {
		t.Fatalf("after the first recovery, %d rows, want 3", n)
	}
	run(t, s2, "INSERT INTO t VALUES (4)")

	s3 := open(t, dir)
	if n := rows(t, s3, "SELECT * FROM t"); n != 4 {
		t.Errorf("after the second recovery, %d rows, want 4", n)
	}
}

// TestTransactionsKeepGoingAfterARecovery : the ids of the transactions that run
// after a recovery are above all those of the log, including the ones that the
// crash left without a commit.
func TestTransactionsKeepGoingAfterARecovery(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE t (a INT)")
	run(t, s, "INSERT INTO t VALUES (1)")
	var maxTx uint64
	for _, r := range readWAL(t, dir) {
		maxTx = max(maxTx, r.TxID)
	}
	s2 := open(t, dir)
	run(t, s2, "INSERT INTO t VALUES (2)")
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	all := readWAL(t, dir)
	last := all[len(all)-1]
	if last.TxID <= maxTx {
		t.Errorf("the last record has the TxID %d, which the first run used (largest %d)", last.TxID, maxTx)
	}
}

// --- a real kill -9 -------------------------------------------------------------

const crashDirEnv = "MONEDB_CRASH_DIR"

// TestCrashHelper is not a test: it is the process that the next test kills. It
// runs statements on the database of MONEDB_CRASH_DIR, tells what it did, and
// kills itself with SIGKILL, like a kill -9 from outside.
func TestCrashHelper(t *testing.T) {
	dir := os.Getenv(crashDirEnv)
	if dir == "" {
		t.Skip("helper of TestKillNine")
	}
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		fmt.Println("new:", err)
		os.Exit(2)
	}
	statements := []string{
		"CREATE TABLE accounts (id INT, owner TEXT, balance INT)",
		"INSERT INTO accounts VALUES (1, 'alice', 100), (2, 'bob', 200)",
		"INSERT INTO accounts VALUES (3, 'carol', 300)",
		"UPDATE accounts SET balance = 250 WHERE id = 2",
		"DELETE FROM accounts WHERE id = 1",
	}
	for _, q := range statements {
		if resp := s.execute(q); strings.HasPrefix(resp, "ERROR") {
			fmt.Println("statement failed:", q, resp)
			os.Exit(3)
		}
		fmt.Println("done:", q)
	}
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {} // the signal cannot be caught: this is never reached
}

// TestKillNine : a process runs statements and is killed by SIGKILL, with no chance
// to flush or close anything. Another process opens the same directory and finds
// every statement that was answered.
func TestKillNine(t *testing.T) {
	if os.Getenv(crashDirEnv) != "" {
		t.Skip("running as the helper")
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$", "-test.v")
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
	if got := strings.Count(out.String(), "done:"); got != 5 {
		t.Fatalf("the helper ran %d statements before it died, want 5\n%s", got, out.String())
	}

	s := open(t, dir)
	resp := run(t, s, "SELECT * FROM accounts")
	for _, want := range []string{"bob", "250", "carol", "300", "(2 rows)"} {
		if !strings.Contains(resp, want) {
			t.Errorf("after the kill, SELECT = %q, which lacks %q", resp, want)
		}
	}
	if strings.Contains(resp, "alice") {
		t.Errorf("the row of alice was deleted before the kill: %q", resp)
	}
}
