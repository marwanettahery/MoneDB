package replication

import (
	"bytes"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

const (
	// quiet is how long a test watches that nothing arrives.
	quiet = 50 * time.Millisecond
	// patience is how long it waits for something that must happen.
	patience = 5 * time.Second
	// smallSegment makes the log cross segments after a few records.
	smallSegment = 128
)

// openLog opens a log of small segments, closed at the end of the test.
func openLog(t *testing.T) *wal.Log {
	t.Helper()
	l, err := wal.Open(t.TempDir(), wal.Options{SegmentSize: smallSegment})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// sample is the i-th record of a deterministic series (every field is used).
func sample(i int) wal.Record {
	return wal.Record{
		Type:    wal.Type(1 + i%5),
		TxID:    uint64(100 + i%3),
		PrevLSN: wal.LSN(i),
		Data:    bytes.Repeat([]byte{byte(i)}, (i*7)%49),
	}
}

// appendSamples appends the records first..first+n-1 of the series and returns
// them with their LSN. They are not durable until flushed.
func appendSamples(t *testing.T, l *wal.Log, first, n int) []wal.Record {
	t.Helper()
	var recs []wal.Record
	for i := first; i < first+n; i++ {
		r := sample(i)
		lsn, err := l.Append(r)
		if err != nil {
			t.Fatalf("Append(%d): %v", i, err)
		}
		r.LSN = lsn
		recs = append(recs, r)
	}
	return recs
}

// appendDurable is appendSamples followed by a Flush.
func appendDurable(t *testing.T, l *wal.Log, first, n int) []wal.Record {
	t.Helper()
	recs := appendSamples(t, l, first, n)
	if err := l.Flush(recs[len(recs)-1].LSN); err != nil {
		t.Fatal(err)
	}
	return recs
}

func checkRecords(t *testing.T, what string, got, want []wal.Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d records, want %d", what, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.LSN != w.LSN || g.Type != w.Type || g.TxID != w.TxID || g.PrevLSN != w.PrevLSN || !bytes.Equal(g.Data, w.Data) {
			t.Errorf("%s: record %d is %+v, want %+v", what, i, g, w)
		}
	}
}

// receiver reads the frames of r in the background.
type receiver struct {
	recs chan wal.Record
	errs chan error
}

func receive(r io.Reader) *receiver {
	rc := &receiver{recs: make(chan wal.Record, 1024), errs: make(chan error, 1)}
	go func() {
		for {
			rec, err := ReadRecord(r)
			if err != nil {
				rc.errs <- err
				return
			}
			rc.recs <- rec
		}
	}()
	return rc
}

// take waits for n records.
func (rc *receiver) take(t *testing.T, n int) []wal.Record {
	t.Helper()
	var recs []wal.Record
	for len(recs) < n {
		select {
		case r := <-rc.recs:
			recs = append(recs, r)
		case err := <-rc.errs:
			t.Fatalf("the stream ended after %d records (want %d): %v", len(recs), n, err)
		case <-time.After(patience):
			t.Fatalf("got %d records, want %d", len(recs), n)
		}
	}
	return recs
}

// none fails the test if a record arrives.
func (rc *receiver) none(t *testing.T, what string) {
	t.Helper()
	select {
	case r := <-rc.recs:
		t.Fatalf("%s: received %+v, want nothing", what, r)
	case <-time.After(quiet):
	}
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
