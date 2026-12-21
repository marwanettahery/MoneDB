package replication

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// streaming runs Stream on a pipe. The receiver reads the other end; the channel
// gives the result of Stream, and the pipe is closed when it returns.
func streaming(ctx context.Context, t *testing.T, l *wal.Log, from wal.LSN) (*receiver, <-chan error, *io.PipeReader) {
	t.Helper()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := Stream(ctx, l, pw, from)
		_ = pw.Close()
		done <- err
	}()
	t.Cleanup(func() { _ = pr.Close() })
	return receive(pr), done, pr
}

func finished(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(patience):
		t.Fatal("Stream did not return")
		return nil
	}
}

// TestStreamSendsTheDurableLog : the records already in the log come first, in
// order and across segments, and then the new ones, but only once durable.
func TestStreamSendsTheDurableLog(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ := streaming(ctx, t, l, wal.FirstLSN)
	checkRecords(t, "the log", rc.take(t, 10), recs)

	more := appendSamples(t, l, 10, 3)
	rc.none(t, "records that are not durable")
	if err := l.Flush(more[2].LSN); err != nil {
		t.Fatal(err)
	}
	checkRecords(t, "the new records", rc.take(t, 3), more)
}

// TestStreamFromTheMiddle : the stream starts at the record that from designates.
func TestStreamFromTheMiddle(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ := streaming(ctx, t, l, recs[6].LSN)
	checkRecords(t, "from record 6", rc.take(t, 4), recs[6:])
	rc.none(t, "after the last record")
}

// TestStreamOfAReplicaUpToDate : a start at the end of the durable log is valid:
// nothing is sent until a record becomes durable (an empty log included).
func TestStreamOfAReplicaUpToDate(t *testing.T) {
	l := openLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ := streaming(ctx, t, l, l.FlushedLSN())
	rc.none(t, "an empty log")
	first := appendDurable(t, l, 0, 2)
	checkRecords(t, "first", rc.take(t, 2), first)

	rc2, _, _ := streaming(ctx, t, l, l.FlushedLSN())
	rc2.none(t, "a replica at the end")
	more := appendDurable(t, l, 2, 1)
	checkRecords(t, "more", rc2.take(t, 1), more)
}

// TestStreamRefusesABadStart : nothing is sent, and the error says why.
func TestStreamRefusesABadStart(t *testing.T) {
	l := openLog(t)
	appendDurable(t, l, 0, 3)
	cases := []struct {
		name string
		from wal.LSN
		want error
	}{
		{"after the end of the durable log", l.FlushedLSN() + 1, ErrAhead},
		{"before the first record", wal.FirstLSN - 1, wal.ErrBadLSN},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := Stream(context.Background(), l, &buf, c.from); !errors.Is(err, c.want) {
				t.Errorf("Stream = %v, want %v", err, c.want)
			}
			if buf.Len() != 0 {
				t.Errorf("%d bytes sent before the refusal", buf.Len())
			}
		})
	}
}

// TestStreamRefusesAStartInsideARecord : the log reads garbage there; Stream says
// so instead of waiting for nothing.
func TestStreamRefusesAStartInsideARecord(t *testing.T) {
	l := openLog(t)
	recs := appendDurable(t, l, 0, 5)
	var buf bytes.Buffer
	for _, from := range []wal.LSN{recs[3].LSN + 1, recs[3].LSN + 5, recs[4].LSN - 1} {
		if err := Stream(context.Background(), l, &buf, from); !errors.Is(err, ErrBadStart) {
			t.Errorf("Stream(from=%d) = %v, want ErrBadStart", from, err)
		}
	}
	if buf.Len() != 0 {
		t.Errorf("%d bytes sent for a bad start", buf.Len())
	}
}

// TestStreamNeverSendsWhatIsNotDurable : a record in the buffer of the log is not
// sent, even when the stream starts after others were flushed.
func TestStreamNeverSendsWhatIsNotDurable(t *testing.T) {
	l := openLog(t)
	durable := appendDurable(t, l, 0, 2)
	appendSamples(t, l, 2, 2) // in memory only
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, _, _ := streaming(ctx, t, l, wal.FirstLSN)
	checkRecords(t, "the durable part", rc.take(t, 2), durable)
	rc.none(t, "the part in memory")
}

// TestStreamStopsOnCancel : a wanted stop is not an error.
func TestStreamStopsOnCancel(t *testing.T) {
	l := openLog(t)
	appendDurable(t, l, 0, 2)
	ctx, cancel := context.WithCancel(context.Background())
	rc, done, _ := streaming(ctx, t, l, wal.FirstLSN)
	rc.take(t, 2)
	cancel()
	if err := finished(t, done); err != nil {
		t.Errorf("Stream after the cancellation = %v, want nil", err)
	}
}

// TestStreamStopsWhenTheLogCloses : ErrClosed.
func TestStreamStopsWhenTheLogCloses(t *testing.T) {
	l := openLog(t)
	rc, done, _ := streaming(context.Background(), t, l, l.FlushedLSN())
	rc.none(t, "an empty log")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := finished(t, done); !errors.Is(err, wal.ErrClosed) {
		t.Errorf("Stream after Close = %v, want wal.ErrClosed", err)
	}
}

// TestStreamStopsWhenTheReplicaLeaves : the error of the write is returned, and
// the stream ends at the first record it could not send.
func TestStreamStopsWhenTheReplicaLeaves(t *testing.T) {
	l := openLog(t)
	_, done, pr := streaming(context.Background(), t, l, l.FlushedLSN())
	_ = pr.Close()
	appendDurable(t, l, 0, 1)
	if err := finished(t, done); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Stream = %v, want the error of the write (io.ErrClosedPipe)", err)
	}
}
