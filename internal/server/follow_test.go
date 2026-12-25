//go:build unix

package server

import (
	"bytes"
	"errors"
	"log/slog"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"
)

// startNode opens a server with cfg on a directory of its own, that serves
// clients (and replicas, when cfg asks for it). logs, when it is not nil, gets
// its log.
func startNode(t *testing.T, cfg Config, logs *syncBuffer) (*Server, func()) {
	t.Helper()
	cfg.DataDir = t.TempDir()
	cfg.ReconnectInterval = retry
	logger := quietLogger()
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	s, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	stop := serving(t, s)
	return s, func() { stop(); _ = s.Close() }
}

// followLoops counts the goroutines that run followLoop in the process.
func followLoops() int {
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	return strings.Count(stacks.String(), "(*Server).followLoop(")
}

// failover is the situation that Follow is for: a primary with two replicas that
// are both up to date. The first replica is promoted, and serves replicas. It has
// not written anything yet: its log is still the old primary's, so a replica that
// went on following the old primary would be given what it writes.
type failover struct {
	oldPrimary, promoted, other *Server
	promotedAddr                string
}

func newFailover(t *testing.T) failover {
	t.Helper()
	oldPrimary, addr := primaryWithUsers(t)
	promoted, stopPromoted := startNode(t, Config{ReplicaOf: addr, ReplicationAddr: "127.0.0.1:0"}, nil)
	t.Cleanup(stopPromoted)
	other, stopOther := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stopOther)
	caughtUp(t, oldPrimary, promoted)
	caughtUp(t, oldPrimary, other)
	if err := promoted.Promote(); err != nil {
		t.Fatal(err)
	}
	return failover{oldPrimary, promoted, other, promoted.ReplicationAddr()}
}

// TestFollowSwitchesToAnotherPrimary : the replica leaves the old primary for the
// one that was chosen, and has what the new one writes.
func TestFollowSwitchesToAnotherPrimary(t *testing.T) {
	f := newFailover(t)
	run(t, f.promoted, "INSERT INTO users VALUES (4, 'dave')")

	if err := f.other.Follow(f.promotedAddr); err != nil {
		t.Fatalf("Follow: %v", err)
	}

	if got := f.other.Status().Following; got != f.promotedAddr {
		t.Errorf("Following = %q, want %q", got, f.promotedAddr)
	}
	sameAnswer(t, f.promoted, f.other, "SELECT * FROM users ORDER BY id")
	run(t, f.promoted, "INSERT INTO users VALUES (5, 'erin')")
	sameAnswer(t, f.promoted, f.other, "SELECT * FROM users ORDER BY id")
	caughtUp(t, f.promoted, f.other)
	sameLog(t, f.promoted, f.other)
}

// TestFollowLeavesTheOldPrimary : nothing that the old primary writes reaches the
// replica any more. The log of the new primary is the old one's so far, so the
// records of the old primary would be accepted if the replica still listened to it.
func TestFollowLeavesTheOldPrimary(t *testing.T) {
	f := newFailover(t)
	if err := f.other.Follow(f.promotedAddr); err != nil {
		t.Fatalf("Follow: %v", err)
	}

	run(t, f.oldPrimary, "INSERT INTO users VALUES (9, 'late')")
	time.Sleep(settle)
	if n := rows(t, f.other, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows, want 3: the replica still follows the old primary", n)
	}
}

// TestFollowOnAPassiveServer : a server that waits for orders is told whom to
// follow, and catches up with it.
func TestFollowOnAPassiveServer(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	passive, stop := startNode(t, Config{Passive: true}, nil)
	t.Cleanup(stop)

	if err := passive.Follow(addr); err != nil {
		t.Fatalf("Follow: %v", err)
	}

	sameAnswer(t, primary, passive, "SELECT * FROM users ORDER BY id")
	if got := passive.Status().Following; got != addr {
		t.Errorf("Following = %q, want %q", got, addr)
	}
}

// TestFollowBeforeServe : the address is kept, and Serve follows it.
func TestFollowBeforeServe(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	s, err := New(Config{DataDir: t.TempDir(), Passive: true, ReconnectInterval: retry}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.Follow(addr); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	if got := s.Status().Following; got != addr {
		t.Errorf("Following = %q before Serve, want %q", got, addr)
	}
	serving(t, s)

	sameAnswer(t, primary, s, "SELECT * FROM users ORDER BY id")
}

// TestFollowTheSamePrimaryAgainChangesNothing : the operator asks at every pass.
// The loop is not restarted: that would drop the connection each time.
func TestFollowTheSamePrimaryAgainChangesNothing(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	logs := &syncBuffer{}
	replica, stop := startNode(t, Config{ReplicaOf: addr}, logs)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)

	for range 3 {
		if err := replica.Follow(addr); err != nil {
			t.Fatalf("Follow: %v", err)
		}
	}

	run(t, primary, "INSERT INTO users VALUES (4, 'dave')")
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
	if n := strings.Count(logs.String(), "replica: following"); n != 1 {
		t.Errorf("the replica started to follow %d times, want 1 (when it started)", n)
	}
}

// TestFollowIsRefusedOnAPrimary : a primary is not a replica, before and after a
// promotion, and nothing changes.
func TestFollowIsRefusedOnAPrimary(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	if err := primary.Follow(addr); !errors.Is(err, ErrNotReplica) {
		t.Errorf("Follow on a primary = %v, want ErrNotReplica", err)
	}
	if got := primary.Status(); got.Role != RolePrimary || got.Following != "" {
		t.Errorf("Status = %+v, want a primary that follows nobody", got)
	}

	replica, stop := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	if err := replica.Promote(); err != nil {
		t.Fatal(err)
	}
	if err := replica.Follow(addr); !errors.Is(err, ErrNotReplica) {
		t.Errorf("Follow on a promoted server = %v, want ErrNotReplica", err)
	}
	run(t, primary, "INSERT INTO users VALUES (9, 'late')")
	time.Sleep(settle)
	if n := rows(t, replica, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows on the promoted server, want 3: it follows again", n)
	}
}

// TestFollowNeedsAnAddress : an empty address is refused, and the replica goes on
// following the primary it had.
func TestFollowNeedsAnAddress(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stop)

	if err := replica.Follow(""); !errors.Is(err, ErrNoPrimaryAddress) {
		t.Errorf("Follow(\"\") = %v, want ErrNoPrimaryAddress", err)
	}
	if got := replica.Status().Following; got != addr {
		t.Errorf("Following = %q, want %q: nothing must change", got, addr)
	}
	run(t, primary, "INSERT INTO users VALUES (4, 'dave')")
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
}

// TestPromoteAfterFollowStopsTheNewLoop : a promoted server follows nobody, also
// when it was told whom to follow after it started.
func TestPromoteAfterFollowStopsTheNewLoop(t *testing.T) {
	f := newFailover(t)
	run(t, f.promoted, "INSERT INTO users VALUES (4, 'dave')")
	if err := f.other.Follow(f.promotedAddr); err != nil {
		t.Fatal(err)
	}
	sameAnswer(t, f.promoted, f.other, "SELECT * FROM users ORDER BY id")
	caughtUp(t, f.promoted, f.other)

	if err := f.other.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if got := f.other.Status(); got.Role != RolePrimary || got.Following != "" {
		t.Errorf("Status = %+v, want a primary that follows nobody", got)
	}
	run(t, f.promoted, "INSERT INTO users VALUES (9, 'late')")
	time.Sleep(settle)
	if n := rows(t, f.other, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows, want 4: the promoted server still follows", n)
	}
}

// TestPromoteLeavesNoFollowLoop : when Promote returns, no loop is left that could
// still append what a primary sends.
func TestPromoteLeavesNoFollowLoop(t *testing.T) {
	before := followLoops()
	primary, addr := primaryWithUsers(t)
	replica, stop := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	if got := followLoops(); got != before+1 {
		t.Fatalf("%d follow loops, want %d: one for the replica", got, before+1)
	}

	if err := replica.Promote(); err != nil {
		t.Fatal(err)
	}
	if got := followLoops(); got != before {
		t.Errorf("%d follow loops after Promote, want %d", got, before)
	}
}

// TestPromoteThatFailsLeavesAReplicaThatFollowsNobody : the loops are stopped
// before the recovery, so a Promote that fails must not leave a status that says
// that the replica follows a primary.
func TestPromoteThatFailsLeavesAReplicaThatFollowsNobody(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	_ = replica.log.Close() // the recovery cannot read it

	if err := replica.Promote(); err == nil {
		t.Fatal("Promote succeeded without a log")
	}
	if got := replica.Status(); got.Role != RoleReplica || got.Following != "" {
		t.Errorf("Status = %+v, want a replica that follows nobody", got)
	}
}

// TestFollowAndPromoteAtTheSameTime : an order to follow and an order to promote
// that arrive together. Whatever the order, nothing crashes or lock ups, the
// server ends as a primary that follows nobody, and the loops are over when the
// server stops (run with -race).
func TestFollowAndPromoteAtTheSameTime(t *testing.T) {
	f := newFailover(t)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			if err := f.other.Follow(f.promotedAddr); err != nil && !errors.Is(err, ErrNotReplica) {
				t.Errorf("Follow: %v", err)
			}
			_ = f.other.Follow(f.oldPrimaryAddr(t))
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(2 * retry)
		if err := f.other.Promote(); err != nil {
			t.Errorf("Promote: %v", err)
		}
	}()
	wg.Wait()

	if got := f.other.Status(); got.Role != RolePrimary || got.Following != "" {
		t.Errorf("Status = %+v, want a primary that follows nobody", got)
	}
}

// oldPrimaryAddr is the replication address of the old primary, which the other
// replica followed before.
func (f failover) oldPrimaryAddr(t *testing.T) string {
	t.Helper()
	return f.oldPrimary.ReplicationAddr()
}
