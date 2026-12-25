//go:build unix

package server

import (
	"testing"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// TestStatusOfAPrimary : its role, and the end of its durable log, read at every
// call.
func TestStatusOfAPrimary(t *testing.T) {
	s := open(t, t.TempDir())
	got := s.Status()
	want := Status{Role: RolePrimary, FlushedLSN: uint64(s.log.FlushedLSN())}
	if got != want {
		t.Fatalf("Status = %+v, want %+v", got, want)
	}

	run(t, s, "CREATE TABLE users (id INT)")
	run(t, s, "INSERT INTO users VALUES (1)")
	after := s.Status()
	if after.FlushedLSN <= got.FlushedLSN {
		t.Errorf("FlushedLSN is %d after two statements, was %d: it must follow the log", after.FlushedLSN, got.FlushedLSN)
	}
	if after.FlushedLSN != uint64(s.log.FlushedLSN()) {
		t.Errorf("FlushedLSN = %d, the log is durable up to %d", after.FlushedLSN, s.log.FlushedLSN())
	}
	if after.Following != "" {
		t.Errorf("a primary follows %q", after.Following)
	}

	// A record that is only in memory is not durable: the status must not count it.
	if _, err := s.log.Append(wal.NewRecord(99, wal.InvalidLSN, wal.Commit{})); err != nil {
		t.Fatal(err)
	}
	if got := s.Status().FlushedLSN; got != after.FlushedLSN || got >= uint64(s.log.EndLSN()) {
		t.Errorf("FlushedLSN = %d with a record in memory (log ends at %d), want %d: only what is durable counts",
			got, s.log.EndLSN(), after.FlushedLSN)
	}
}

// TestStatusOfAReplica : its role, what it follows, and how much of the log of the
// primary it has received.
func TestStatusOfAReplica(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)

	got := replica.Status()
	want := Status{Role: RoleReplica, FlushedLSN: uint64(primary.log.FlushedLSN()), Following: addr}
	if got != want {
		t.Errorf("Status = %+v, want %+v", got, want)
	}
}

// TestStatusOfAPromotedReplica : a primary that follows nothing any more.
func TestStatusOfAPromotedReplica(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	if err := replica.Promote(); err != nil {
		t.Fatal(err)
	}
	got := replica.Status()
	if got.Role != RolePrimary || got.Following != "" {
		t.Errorf("Status after Promote = %+v, want a primary that follows nothing", got)
	}
	if got.FlushedLSN != uint64(replica.log.FlushedLSN()) || wal.LSN(got.FlushedLSN) < primary.log.FlushedLSN() {
		t.Errorf("FlushedLSN = %d: it must be the end of its own log, which has everything the primary had (%d)",
			got.FlushedLSN, primary.log.FlushedLSN())
	}
}
