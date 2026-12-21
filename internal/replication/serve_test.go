package replication

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// serving runs Serve on a free port. stop cancels it and checks that it returns
// nil.
func serving(t *testing.T, l *wal.Log) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln, l, quietLogger()) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve = %v, want nil", err)
			}
		case <-time.After(patience):
			t.Error("Serve did not return after the cancellation")
		}
	}
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

// replica connects, sends its start, and reads the frames.
func replica(t *testing.T, addr string, from wal.LSN) (*receiver, net.Conn) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := WriteStart(conn, from); err != nil {
		t.Fatal(err)
	}
	return receive(conn), conn
}

// TestServe : replicas that start at different places, together, get what they
// asked for and then the new records; one of them leaving does not touch the
// others; the cancellation ends everything.
func TestServe(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 6)
	addr, stop := serving(t, l)

	full, _ := replica(t, addr, wal.FirstLSN)
	tail, tailConn := replica(t, addr, recs[4].LSN)
	checkRecords(t, "full replica", full.take(t, 6), recs)
	checkRecords(t, "tail replica", tail.take(t, 2), recs[4:])

	_ = tailConn.Close() // a replica leaves
	more := appendDurable(t, l, 6, 2)
	checkRecords(t, "full replica, new records", full.take(t, 2), more)

	stop()
	select {
	case err := <-full.errs:
		if err != io.EOF && err != io.ErrUnexpectedEOF { //nolint:errorlint // plain comparison of the two ends of a stream
			t.Logf("the stream ended with %v", err) // a reset is as good as an EOF
		}
	case <-time.After(patience):
		t.Error("the connection of a replica is still open after Serve returned")
	}
}

// TestServeRefusesABadReplica : a replica that is ahead is disconnected, and the
// primary goes on.
func TestServeRefusesABadReplica(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 2)
	addr, _ := serving(t, l)

	bad, _ := replica(t, addr, l.FlushedLSN()+100)
	select {
	case err := <-bad.errs:
		t.Logf("the replica that is ahead was disconnected: %v", err)
	case <-time.After(patience):
		t.Error("a replica that is ahead was not disconnected")
	}

	good, _ := replica(t, addr, wal.FirstLSN)
	checkRecords(t, "a good replica after a bad one", good.take(t, 2), recs)
}

// TestServeSilentReplica : a replica that connects and sends no start does not
// block the others, and the cancellation frees it.
func TestServeSilentReplica(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 1)
	addr, stop := serving(t, l)

	silent, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })

	good, _ := replica(t, addr, wal.FirstLSN)
	checkRecords(t, "a replica next to a silent one", good.take(t, 1), recs)
	stop() // must not wait for the silent replica
}
