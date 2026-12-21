package replication

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// readAll reads the whole log: every record, LSN included.
func readAll(t *testing.T, l *wal.Log) []wal.Record {
	t.Helper()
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

// following runs Follow in the background; the channel gives its result.
func following(ctx context.Context, addr string, l *wal.Log) <-chan error {
	done := make(chan error, 1)
	go func() { done <- Follow(ctx, addr, l) }()
	return done
}

func followResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(patience):
		t.Fatal("Follow did not return")
		return nil
	}
}

// caughtUp waits until the replica has everything that the primary has durable.
func caughtUp(t *testing.T, primary, replica *wal.Log) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for replica.FlushedLSN() != primary.FlushedLSN() {
		if time.Now().After(deadline) {
			t.Fatalf("the replica is at %d, the primary at %d", replica.FlushedLSN(), primary.FlushedLSN())
		}
		time.Sleep(time.Millisecond)
	}
}

// fakePrimary is a server that does what the test says with each replica that
// connects: it gets the connection and the start that the replica sent.
func fakePrimary(t *testing.T, behave func(conn net.Conn, from wal.LSN)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if from, err := ReadStart(conn); err == nil {
					behave(conn, from)
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// TestFollowCopiesTheLog : the replica gets the whole log of the primary, then
// the new records, and its log is the same: same LSNs, across segments, and
// still there after the replica restarts.
func TestFollowCopiesTheLog(t *testing.T) {
	primary := openLog(t)
	appendDurable(t, primary, 0, 10)
	addr, _ := serving(t, primary)

	dir := t.TempDir()
	replica, err := wal.Open(dir, wal.Options{SegmentSize: smallSegment})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := following(ctx, addr, replica)
	caughtUp(t, primary, replica)

	appendDurable(t, primary, 10, 5) // while it follows
	caughtUp(t, primary, replica)
	cancel()
	if err := followResult(t, done); err != nil {
		t.Fatalf("Follow after the cancellation = %v, want nil", err)
	}
	checkRecords(t, "the replica", readAll(t, replica), readAll(t, primary))

	if err := replica.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := wal.Open(dir, wal.Options{SegmentSize: smallSegment})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if reopened.EndLSN() != primary.FlushedLSN() {
		t.Errorf("after a restart the replica ends at %d, want %d", reopened.EndLSN(), primary.FlushedLSN())
	}
}

// TestFollowResumes : a second Follow on the same log asks for what is missing
// only, and nothing is received twice.
func TestFollowResumes(t *testing.T) {
	primary := openLog(t)
	appendDurable(t, primary, 0, 4)
	addr, _ := serving(t, primary)
	replica := openLog(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := following(ctx, addr, replica)
	caughtUp(t, primary, replica)
	cancel()
	if err := followResult(t, done); err != nil {
		t.Fatal(err)
	}

	appendDurable(t, primary, 4, 6) // the replica was away
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := following(ctx2, addr, replica)
	caughtUp(t, primary, replica)
	cancel2()
	if err := followResult(t, done2); err != nil {
		t.Fatal(err)
	}
	checkRecords(t, "the replica", readAll(t, replica), readAll(t, primary))
}

// TestFollowLosesThePrimary : the records that came are kept and durable, and the
// error says that the connection is lost, whether the primary closes between two
// frames or in the middle of one (the half frame is not appended).
func TestFollowLosesThePrimary(t *testing.T) {
	cases := []struct {
		name string
		cut  int // bytes of the second frame that the primary sends before it leaves
		want error
	}{
		{"between two frames", 0, io.EOF},
		{"in the middle of a frame", 10, io.ErrUnexpectedEOF},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			source := openLog(t)
			recs := appendDurable(t, source, 0, 2)
			addr := fakePrimary(t, func(conn net.Conn, _ wal.LSN) {
				_ = WriteRecord(conn, recs[0])
				second := frameOf(t, recs[1])
				_, _ = conn.Write(second[:c.cut])
			})
			replica := openLog(t)
			err := Follow(context.Background(), addr, replica)
			if !errors.Is(err, c.want) {
				t.Errorf("Follow = %v, want %v", err, c.want)
			}
			checkRecords(t, "what came", readAll(t, replica), recs[:1])
			if replica.FlushedLSN() != replica.EndLSN() {
				t.Error("what came is not durable")
			}
		})
	}
}

// TestFollowDiverged : a record that is not in sequence is not appended.
func TestFollowDiverged(t *testing.T) {
	source := openLog(t)
	recs := appendDurable(t, source, 0, 3)
	addr := fakePrimary(t, func(conn net.Conn, _ wal.LSN) {
		_ = WriteRecord(conn, recs[0])
		skipped := recs[2] // not the LSN that follows recs[0]
		_ = WriteRecord(conn, skipped)
	})
	replica := openLog(t)
	if err := Follow(context.Background(), addr, replica); !errors.Is(err, ErrDiverged) {
		t.Errorf("Follow = %v, want ErrDiverged", err)
	}
	checkRecords(t, "the replica", readAll(t, replica), recs[:1])
}

// TestFollowBadFrame : what the primary sends is checked.
func TestFollowBadFrame(t *testing.T) {
	addr := fakePrimary(t, func(conn net.Conn, from wal.LSN) {
		bad := frameOf(t, wal.Record{LSN: from, Type: 1, TxID: 1})
		bad[wantTypeOffset] = 0
		_, _ = conn.Write(bad)
	})
	replica := openLog(t)
	if err := Follow(context.Background(), addr, replica); !errors.Is(err, ErrBadFrame) {
		t.Errorf("Follow = %v, want ErrBadFrame", err)
	}
	if replica.EndLSN() != wal.FirstLSN {
		t.Error("a record was appended for a bad frame")
	}
}

// TestFollowAskedFromTheEndOfItsLog : the start that the primary gets is the end
// of the log of the replica; a primary that refuses it (it closes at once) is a
// lost connection.
func TestFollowAskedFromTheEndOfItsLog(t *testing.T) {
	replica := openLog(t)
	appendDurable(t, replica, 0, 3)
	asked := make(chan wal.LSN, 1)
	addr := fakePrimary(t, func(_ net.Conn, from wal.LSN) { asked <- from })
	err := Follow(context.Background(), addr, replica)
	if !errors.Is(err, io.EOF) {
		t.Errorf("Follow = %v, want a lost connection (io.EOF)", err)
	}
	select {
	case got := <-asked:
		if got != replica.EndLSN() {
			t.Errorf("the primary was asked from %d, want %d", got, replica.EndLSN())
		}
	case <-time.After(patience):
		t.Error("the primary was not asked for anything")
	}
}

// TestFollowCannotConnect : the error of the dial, with the address.
func TestFollowCannotConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nobody listens there any more
	err = Follow(context.Background(), addr, openLog(t))
	if err == nil {
		t.Fatal("Follow = nil, want the error of the dial")
	}
	if !strings.Contains(err.Error(), addr) {
		t.Errorf("the error %q does not name the address %s", err, addr)
	}
}

// TestFollowOnAClosedLog : the error of the log.
func TestFollowOnAClosedLog(t *testing.T) {
	source := openLog(t)
	appendDurable(t, source, 0, 1)
	addr, _ := serving(t, source)
	replica := openLog(t)
	if err := replica.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Follow(context.Background(), addr, replica); !errors.Is(err, wal.ErrClosed) {
		t.Errorf("Follow on a closed log = %v, want wal.ErrClosed", err)
	}
}
