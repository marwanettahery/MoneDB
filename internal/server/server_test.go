package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/executor"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/types"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// open returns a server working on dir, closed at the end of the test.
func open(t *testing.T, dir string) *Server {
	t.Helper()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatalf("New(%q): %v", dir, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// run executes query and fails the test if the response is an error.
func run(t *testing.T, s *Server, query string) string {
	t.Helper()
	resp := s.execute(query)
	if strings.HasPrefix(resp, "ERROR") {
		t.Fatalf("execute(%q) = %q", query, resp)
	}
	return resp
}

func TestNewCreatesTheDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatalf("database file: %v", err)
	}
	if info.Size() == 0 {
		t.Error("database file is empty: the system page of the catalog was not written")
	}
}

func TestNewFailsOnUnusableDataDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does", "not", "exist")
	if s, err := New(Config{DataDir: missing}, quietLogger()); err == nil {
		_ = s.Close()
		t.Fatal("New on a missing directory: want an error")
	}

	// A file whose size is not a multiple of the page size is corrupt.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, dbFileName), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := New(Config{DataDir: dir}, quietLogger()); err == nil {
		_ = s.Close()
		t.Fatal("New on a corrupt file: want an error")
	}
}

func TestExecuteSQL(t *testing.T) {
	s := open(t, t.TempDir())

	steps := []struct{ query, want string }{
		{"CREATE TABLE users (id INT PRIMARY KEY, name TEXT NOT NULL, active BOOL)", "CREATE TABLE"},
		{"INSERT INTO users VALUES (1, 'alice', TRUE), (2, 'bob', FALSE)", "INSERT 2"},
		{"INSERT INTO users (name, id) VALUES ('carol', 3)", "INSERT 1"},
		{"SELECT id, name FROM users", " id | name\n----+-------\n 1  | alice\n 2  | bob\n 3  | carol\n(3 rows)"},
		{"SELECT * FROM users", " id | name  | active\n----+-------+--------\n 1  | alice | true\n 2  | bob   | false\n 3  | carol | NULL\n(3 rows)"},
		{"select name from users", " name\n-------\n alice\n bob\n carol\n(3 rows)"},
		{"SELECT name FROM users ORDER BY name DESC LIMIT 2", " name\n-------\n carol\n bob\n(2 rows)"},
		{"SELECT id FROM users ORDER BY id DESC", " id\n----\n 3\n 2\n 1\n(3 rows)"},
		{"SELECT id FROM users WHERE id > 1 ORDER BY id DESC LIMIT 1 OFFSET 1", " id\n----\n 2\n(1 row)"},
		{"SELECT id FROM users LIMIT 0", " id\n----\n(0 rows)"},
		{"SELECT name FROM users WHERE id >= 2", " name\n-------\n bob\n carol\n(2 rows)"},
		{"SELECT id FROM users WHERE active", " id\n----\n 1\n(1 row)"},
		{"SELECT name FROM users WHERE id > 1 AND NOT (name = 'bob')", " name\n-------\n carol\n(1 row)"},
		{"SELECT id FROM users WHERE id = 1 OR name = 'bob'", " id\n----\n 1\n 2\n(2 rows)"},
		{"SELECT id FROM users WHERE name = 'zed'", " id\n----\n(0 rows)"},
		{"UPDATE users SET name = 'dan' WHERE id = 3", "UPDATE 1"},
		{"SELECT name FROM users WHERE id = 3", " name\n------\n dan\n(1 row)"},
		{"UPDATE users SET active = TRUE, name = NULL WHERE id = 99", "UPDATE 0"},
		{"UPDATE users SET active = TRUE", "UPDATE 3"},
		{"SELECT id FROM users WHERE active", " id\n----\n 1\n 2\n 3\n(3 rows)"},
		{"DELETE FROM users WHERE id = 2", "DELETE 1"},
		{"SELECT id FROM users", " id\n----\n 1\n 3\n(2 rows)"},
		{"DELETE FROM users WHERE id = 99", "DELETE 0"},
		{"DELETE FROM users WHERE NOT (id = 1)", "DELETE 1"},
		{"DELETE FROM users", "DELETE 1"},
		{"SELECT id FROM users", " id\n----\n(0 rows)"},
	}
	for _, st := range steps {
		if got := s.execute(st.query); got != st.want {
			t.Errorf("execute(%q) =\n%q\nwant\n%q", st.query, got, st.want)
		}
	}
}

func TestExecuteEmptyTable(t *testing.T) {
	s := open(t, t.TempDir())
	run(t, s, "CREATE TABLE t (a INT)")
	want := " a\n---\n(0 rows)"
	if got := s.execute("SELECT a FROM t"); got != want {
		t.Errorf("SELECT on an empty table =\n%q\nwant\n%q", got, want)
	}
}

func TestExecuteErrors(t *testing.T) {
	s := open(t, t.TempDir())
	run(t, s, "CREATE TABLE t (a INT)")

	queries := []string{
		"",                              // empty query
		"SELEC a FROM t",                // syntax error
		"INSERT INTO t VALUES (1",       // syntax error
		"SELECT a FROM nope",            // unknown table
		"SELECT zzz FROM t",             // unknown column
		"INSERT INTO t VALUES ('text')", // type mismatch
		"INSERT INTO t VALUES (1, 2)",   // wrong number of values
		"CREATE TABLE t (b INT)",        // table already exists
		"DROP TABLE t",                  // not implemented
	}
	for _, q := range queries {
		got := s.execute(q)
		if !strings.HasPrefix(got, "ERROR: ") {
			t.Errorf("execute(%q) = %q, want a response starting with \"ERROR: \"", q, got)
		}
		if strings.Contains(got, "\n") {
			t.Errorf("execute(%q) = %q: an error must fit on one line", q, got)
		}
	}

	// The server is still usable after errors.
	if got := s.execute("INSERT INTO t VALUES (7)"); got != "INSERT 1" {
		t.Errorf("INSERT after errors = %q, want %q", got, "INSERT 1")
	}
}

func TestDataSurvivesRestart(t *testing.T) {
	dir := t.TempDir()

	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob')")
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2 := open(t, dir)
	want := " id | name\n----+-------\n 1  | alice\n 2  | bob\n(2 rows)"
	if got := s2.execute("SELECT * FROM users"); got != want {
		t.Errorf("after restart =\n%q\nwant\n%q", got, want)
	}
	run(t, s2, "INSERT INTO users VALUES (3, 'carol')")
	if got := s2.execute("SELECT id FROM users"); !strings.HasSuffix(got, "(3 rows)") {
		t.Errorf("after a second INSERT = %q, want 3 rows", got)
	}
}

// TestConcurrentClients runs under -race: the statements of several clients
// must not step on each other.
func TestConcurrentClients(t *testing.T) {
	s := open(t, t.TempDir())
	run(t, s, "CREATE TABLE t (n INT)")

	const clients, perClient = 8, 25
	var wg sync.WaitGroup
	for c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perClient {
				if resp := s.execute(fmt.Sprintf("INSERT INTO t VALUES (%d)", c*perClient+i)); resp != "INSERT 1" {
					t.Errorf("client %d: INSERT = %q", c, resp)
					return
				}
			}
		}()
	}
	wg.Wait()

	want := fmt.Sprintf("(%d rows)", clients*perClient)
	if got := s.execute("SELECT n FROM t"); !strings.HasSuffix(got, want) {
		t.Errorf("after the concurrent inserts, SELECT ends with %q, want %q", got[max(0, len(got)-20):], want)
	}
}

func TestFormatResult(t *testing.T) {
	sel := &ast.SelectStmt{}
	rows := func(r ...[]types.Value) [][]types.Value { return r }
	row := func(v ...types.Value) []types.Value { return v }

	tests := []struct {
		name string
		stmt ast.Statement
		res  *executor.Result
		want string
	}{
		{"create", &ast.CreateTableStmt{}, &executor.Result{}, "CREATE TABLE"},
		{"insert", &ast.InsertStmt{}, &executor.Result{Affected: 3}, "INSERT 3"},
		{"insert none", &ast.InsertStmt{}, &executor.Result{}, "INSERT 0"},
		{"delete", &ast.DeleteStmt{}, &executor.Result{Affected: 2}, "DELETE 2"},
		{"delete none", &ast.DeleteStmt{}, &executor.Result{}, "DELETE 0"},
		{"update", &ast.UpdateStmt{}, &executor.Result{Affected: 4}, "UPDATE 4"},
		{"update none", &ast.UpdateStmt{}, &executor.Result{}, "UPDATE 0"},
		{
			"one row", sel,
			&executor.Result{Columns: []string{"id"}, Rows: rows(row(types.NewInt(42)))},
			" id\n----\n 42\n(1 row)",
		},
		{
			"widest cell wins", sel,
			&executor.Result{
				Columns: []string{"a", "bb"},
				Rows:    rows(row(types.NewText("long text"), types.NewInt(1)), row(types.NewText("x"), types.NewInt(22))),
			},
			" a         | bb\n-----------+----\n long text | 1\n x         | 22\n(2 rows)",
		},
		{
			"null and bool", sel,
			&executor.Result{
				Columns: []string{"a", "b"},
				Rows:    rows(row(types.Null(), types.NewBool(true))),
			},
			" a    | b\n------+------\n NULL | true\n(1 row)",
		},
		{
			"empty text never gives an empty line", sel,
			&executor.Result{Columns: []string{"s"}, Rows: rows(row(types.NewText("")))},
			" s\n---\n \n(1 row)",
		},
		{
			"no rows", sel,
			&executor.Result{Columns: []string{"id", "name"}},
			" id | name\n----+------\n(0 rows)",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatResult(tc.stmt, tc.res)
			if got != tc.want {
				t.Errorf("formatResult =\n%q\nwant\n%q", got, tc.want)
			}
			for _, line := range strings.Split(got, "\n") {
				if line == "" {
					t.Errorf("formatResult has an empty line, which would end the response early: %q", got)
				}
			}
		})
	}
}

// TestProtocol talks to handle() the way monesql does: one line in, a response
// out that ends with an empty line.
func TestProtocol(t *testing.T) {
	s := open(t, t.TempDir())
	server, client := net.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handle(ctx, server)
	}()

	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	reply := bufio.NewReader(client)
	ask := func(query string) string {
		t.Helper()
		if _, err := fmt.Fprintln(client, query); err != nil {
			t.Fatalf("write %q: %v", query, err)
		}
		var lines []string
		for {
			line, err := reply.ReadString('\n')
			if err != nil {
				t.Fatalf("read the response to %q: %v (got %q)", query, err, lines)
			}
			if line == "\n" {
				return strings.Join(lines, "")
			}
			lines = append(lines, line)
		}
	}

	if got := ask("CREATE TABLE t (a INT, b TEXT)"); got != "CREATE TABLE\n" {
		t.Errorf("CREATE = %q", got)
	}
	if got := ask("INSERT INTO t VALUES (1, 'x'), (2, 'y')"); got != "INSERT 2\n" {
		t.Errorf("INSERT = %q", got)
	}
	want := " a | b\n---+---\n 1 | x\n 2 | y\n(2 rows)\n"
	if got := ask("SELECT * FROM t"); got != want {
		t.Errorf("SELECT = %q, want %q", got, want)
	}
	if got := ask("SELECT * FROM nope"); !strings.HasPrefix(got, "ERROR: ") {
		t.Errorf("unknown table = %q, want an error", got)
	}

	_ = client.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handle did not return after the client left")
	}
}

// startServe runs Serve on a free port and returns its address and a function
// that stops it and returns what Serve returned.
func startServe(t *testing.T, s *Server) (addr string, stop func() error) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.Serve(ctx, ln) }()

	var once sync.Once
	var result error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case result = <-errc:
			case <-time.After(5 * time.Second):
				t.Error("Serve did not return within 5s after the cancellation")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return ln.Addr().String(), stop
}

// dial connects to addr and returns a function that sends a query and reads
// the response up to the empty line.
func dial(t *testing.T, addr string) (ask func(string) string, conn net.Conn) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	reply := bufio.NewReader(conn)
	ask = func(query string) string {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintln(conn, query); err != nil {
			t.Fatalf("write %q: %v", query, err)
		}
		var b strings.Builder
		for {
			line, err := reply.ReadString('\n')
			if err != nil {
				t.Fatalf("read the response to %q: %v", query, err)
			}
			if line == "\n" {
				return b.String()
			}
			b.WriteString(line)
		}
	}
	return ask, conn
}

func TestServeSeveralClients(t *testing.T) {
	s := open(t, t.TempDir())
	addr, _ := startServe(t, s)

	askA, _ := dial(t, addr)
	askB, _ := dial(t, addr)

	if got := askA("CREATE TABLE t (n INT)"); got != "CREATE TABLE\n" {
		t.Errorf("A: CREATE = %q", got)
	}
	// B is connected at the same time and sees what A did.
	if got := askB("INSERT INTO t VALUES (1), (2)"); got != "INSERT 2\n" {
		t.Errorf("B: INSERT = %q", got)
	}
	if got := askA("SELECT n FROM t"); got != " n\n---\n 1\n 2\n(2 rows)\n" {
		t.Errorf("A: SELECT = %q", got)
	}

	// A client leaving does not disturb the other one.
	_, connA := dial(t, addr)
	_ = connA.Close()
	if got := askB("SELECT n FROM t"); !strings.HasSuffix(got, "(2 rows)\n") {
		t.Errorf("B after another client left: %q", got)
	}
}

func TestServeStopsOnCancelEvenWithIdleClients(t *testing.T) {
	s := open(t, t.TempDir())
	addr, stop := startServe(t, s)

	// Two clients connected and silent: their handlers are blocked reading.
	_, conn1 := dial(t, addr)
	_, conn2 := dial(t, addr)

	if err := stop(); err != nil {
		t.Fatalf("Serve returned %v on cancellation, want nil", err)
	}

	// Serve returned, so the handlers are over and the connections closed.
	for i, c := range []net.Conn{conn1, conn2} {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
			t.Errorf("client %d: connection still open after Serve returned (err=%v)", i, err)
		}
	}

	// The listener is closed too.
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Error("the listener still accepts connections after Serve returned")
	}
}

func TestServeReturnsNilWhenListenerIsClosed(t *testing.T) {
	s := open(t, t.TempDir())
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { errc <- s.Serve(context.Background(), ln) }()
	time.Sleep(50 * time.Millisecond)
	_ = ln.Close()

	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("Serve = %v after the listener was closed, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the listener was closed")
	}
}

func TestListenAndServe(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{Addr: "127.0.0.1:0", DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.ListenAndServe(ctx) }()
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("ListenAndServe = %v after the cancellation, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ListenAndServe did not return after the cancellation")
	}
}

func TestListenAndServeBadAddress(t *testing.T) {
	s := open(t, t.TempDir())
	s.cfg.Addr = "not an address"
	err := s.ListenAndServe(context.Background())
	if err == nil || !strings.Contains(err.Error(), "listen not an address") {
		t.Errorf("ListenAndServe on a bad address = %v, want an error starting with \"listen not an address\"", err)
	}
}
