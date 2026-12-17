package txn

import (
	"testing"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// appendWithTxID writes a record of the transaction txID, and flushes the log.
func appendWithTxID(t *testing.T, l *wal.Log, txID uint64) {
	t.Helper()
	if _, err := l.Append(wal.NewRecord(txID, wal.InvalidLSN, wal.Commit{})); err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}
}

func openLog(t *testing.T, dir string, segSize int64) *wal.Log {
	t.Helper()
	l, err := wal.Open(dir, wal.Options{SegmentSize: segSize})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// TestNextTxIDEmptyLog : a log without a record starts at 1 (0 is not an id).
func TestNextTxIDEmptyLog(t *testing.T) {
	l := openLog(t, t.TempDir(), 0)
	got, err := NextTxID(l)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Errorf("NextTxID = %d, want 1", got)
	}
}

// TestNextTxIDIsAfterTheLargest : the largest id wins, wherever it is in the log.
func TestNextTxIDIsAfterTheLargest(t *testing.T) {
	l := openLog(t, t.TempDir(), 0)
	for _, id := range []uint64{5, 9, 7, 2} {
		appendWithTxID(t, l, id)
	}
	got, err := NextTxID(l)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10 {
		t.Errorf("NextTxID = %d, want 10", got)
	}
}

// TestNextTxIDManySegments : the whole log is read, not only the first segment
// or the last record.
func TestNextTxIDManySegments(t *testing.T) {
	l := openLog(t, t.TempDir(), 128)
	for id := uint64(1); id <= 60; id++ {
		appendWithTxID(t, l, id)
	}
	appendWithTxID(t, l, 1000) // the largest, in the middle
	for id := uint64(1); id <= 60; id++ {
		appendWithTxID(t, l, id)
	}
	got, err := NextTxID(l)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1001 {
		t.Errorf("NextTxID = %d, want 1001", got)
	}
}

// TestNextTxIDAfterReopen : the case of the server: the log is closed and opened
// again, and the manager does not give an id that the first run used.
func TestNextTxIDAfterReopen(t *testing.T) {
	dir := t.TempDir()
	l, err := wal.Open(dir, wal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(l, 1)
	for range 3 {
		tx := m.Begin()
		if _, err := tx.Append(wal.Insert{RelID: 1, Page: 1, Slot: 0, Tuple: []byte("x")}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l2 := openLog(t, dir, 0)
	next, err := NextTxID(l2)
	if err != nil {
		t.Fatal(err)
	}
	if next != 4 {
		t.Fatalf("NextTxID = %d, want 4", next)
	}
	if id := NewManager(l2, next).Begin().ID(); id != 4 {
		t.Errorf("the first transaction after the restart has the id %d, want 4", id)
	}
}
