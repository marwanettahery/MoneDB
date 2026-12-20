//go:build unix

package server

import (
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// controlLSN is the LSN that the control file of the log of dir holds.
func controlLSN(t *testing.T, dir string) wal.LSN {
	t.Helper()
	lsn, err := wal.ReadControl(filepath.Join(dir, walDirName))
	if err != nil {
		t.Fatal(err)
	}
	return lsn
}

// startLoserOf is startLoser with a transaction of the Manager of the server, the
// one that a checkpoint asks: two copies of a row are inserted, the row is
// deleted, and the transaction is left running, or aborted when abort is true (the
// Abort of the engine writes its record and undoes nothing).
func startLoserOf(t *testing.T, s *Server, abort bool) {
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
	tx := s.txns.Begin()
	for range 2 {
		if _, err := f.Insert(tx, tuple); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Delete(tx, rid); err != nil {
		t.Fatal(err)
	}
	if abort {
		if err := tx.Abort(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCheckpointThenCrash : the statements before the checkpoint are in the data
// file, the one after is only in the log. After the crash the table has all of
// them, and the control file points at the checkpoint.
func TestCheckpointThenCrash(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	if err := s.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if controlLSN(t, dir) == wal.InvalidLSN {
		t.Error("no control file after the checkpoint")
	}
	run(t, s, "INSERT INTO users VALUES (4, 'dave')")

	s2 := crash(t, dir)
	if n := rows(t, s2, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows after the crash, want 4", n)
	}
	// and the database goes on: new ids, new statements
	run(t, s2, "INSERT INTO users VALUES (5, 'erin')")
	s3 := crash(t, dir)
	if n := rows(t, s3, "SELECT * FROM users"); n != 5 {
		t.Errorf("users has %d rows after a second crash, want 5", n)
	}
}

// TestCheckpointKeepsARunningTransaction : a transaction that began before the
// checkpoint and never committed is rolled back after the crash, although the
// recovery does not read its first records.
func TestCheckpointKeepsARunningTransaction(t *testing.T) {
	for _, abort := range []bool{false, true} {
		name := "running"
		if abort {
			name = "aborted"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := crash(t, dir)
			run(t, s, "CREATE TABLE users (id INT, name TEXT)")
			run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
			startLoserOf(t, s, abort)
			if err := s.Checkpoint(); err != nil {
				t.Fatalf("Checkpoint: %v", err)
			}

			s2 := crash(t, dir)
			wantUsers(t, s2)
			if n := compensations(t, dir); n != 3 {
				t.Errorf("%d compensation records in the log, want 3 (two inserts and a delete undone)", n)
			}
			run(t, s2, "INSERT INTO users VALUES (4, 'dave')")
			if n := rows(t, s2, "SELECT * FROM users"); n != 4 {
				t.Errorf("users has %d rows, want 4", n)
			}
		})
	}
}

// TestCheckpointOfAFreshServer : nothing to write, and it works.
func TestCheckpointOfAFreshServer(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	if err := s.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	s2 := crash(t, dir)
	run(t, s2, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s2, "INSERT INTO users VALUES (1, 'alice')")
	s3 := crash(t, dir)
	if n := rows(t, s3, "SELECT * FROM users"); n != 1 {
		t.Errorf("users has %d rows, want 1", n)
	}
}

// TestCheckpointKeepsTheIDsApart : the transactions that start after a checkpoint
// and a restart get ids that no record has, even those that the recovery did not
// read.
func TestCheckpointKeepsTheIDsApart(t *testing.T) {
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	for i := range 5 {
		run(t, s, "INSERT INTO users VALUES ("+string(rune('1'+i))+", 'x')")
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}

	s2 := crash(t, dir)
	run(t, s2, "INSERT INTO users VALUES (9, 'y')")
	seen := map[uint64]bool{}
	for _, rec := range readWAL(t, dir) {
		if rec.Type != wal.TypeCommit {
			continue
		}
		if seen[rec.TxID] {
			t.Errorf("the id %d has two Commit records", rec.TxID)
		}
		seen[rec.TxID] = true
	}
	if len(seen) != 7 { // CREATE TABLE, five INSERT, and the one after the restart
		t.Errorf("%d transactions committed, want 7", len(seen))
	}
}
