package wal

import (
	"bytes"
	"errors"
	"testing"
)

// TestEncodeCheckpointLayout : the exact bytes of a Checkpoint.
func TestEncodeCheckpointLayout(t *testing.T) {
	c := Checkpoint{
		RedoLSN:  0x1122334455667788,
		NextTxID: 0x0102030405060708,
		Txs:      []TxState{{TxID: 0x0A0B, LastLSN: 0x0C0D}, {TxID: 9, LastLSN: 0x4000}},
	}
	want := []byte{
		0x88, 0x77, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11, // RedoLSN
		0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01, // NextTxID
		0x02, 0x00, 0x00, 0x00, // two transactions
		0x0B, 0x0A, 0, 0, 0, 0, 0, 0, // TxID of the first
		0x0D, 0x0C, 0, 0, 0, 0, 0, 0, // LastLSN of the first
		0x09, 0, 0, 0, 0, 0, 0, 0, // TxID of the second
		0x00, 0x40, 0, 0, 0, 0, 0, 0, // LastLSN of the second
	}
	if got := c.Encode(); !bytes.Equal(got, want) {
		t.Errorf("Checkpoint.Encode() = % x, want % x", got, want)
	}
}

// TestEncodeCheckpointWithoutTx : no transaction is a body of 20 bytes, and a nil
// slice of transactions is the same as an empty one.
func TestEncodeCheckpointWithoutTx(t *testing.T) {
	for name, c := range map[string]Checkpoint{
		"nil":   {RedoLSN: 8, NextTxID: 3},
		"empty": {RedoLSN: 8, NextTxID: 3, Txs: []TxState{}},
	} {
		got := c.Encode()
		if len(got) != checkpointHeaderSize {
			t.Errorf("%s: Encode() has %d bytes, want %d", name, len(got), checkpointHeaderSize)
			continue
		}
		if n := got[16] | got[17] | got[18] | got[19]; n != 0 {
			t.Errorf("%s: the number of transactions is not 0: % x", name, got[16:20])
		}
	}
}

// TestEncodeCheckpointSize : 20 bytes, and 16 more for every transaction.
func TestEncodeCheckpointSize(t *testing.T) {
	for _, n := range []int{0, 1, 2, 10, 1000} {
		if got, want := len(manyTxs(n).Encode()), checkpointHeaderSize+n*checkpointTxSize; got != want {
			t.Errorf("%d transactions: %d bytes, want %d", n, got, want)
		}
	}
}

// TestEncodeCheckpointDoesNotAlias : Encode returns a new slice, and the
// Checkpoint is not changed by it or by what is done with the result.
func TestEncodeCheckpointDoesNotAlias(t *testing.T) {
	c := Checkpoint{RedoLSN: 8, NextTxID: 3, Txs: []TxState{{TxID: 1, LastLSN: 8}}}
	b := c.Encode()
	for i := range b {
		b[i] = 0xFF
	}
	if c.RedoLSN != 8 || c.NextTxID != 3 || c.Txs[0] != (TxState{TxID: 1, LastLSN: 8}) {
		t.Errorf("the Checkpoint changed: %+v", c)
	}
	if again := c.Encode(); bytes.Equal(again, b) {
		t.Error("Encode returned the same slice twice")
	}
}

// TestDecodeCheckpointDoesNotAlias : the transactions of the result are a copy:
// changing the data afterwards changes nothing.
func TestDecodeCheckpointDoesNotAlias(t *testing.T) {
	data := Checkpoint{RedoLSN: 8, NextTxID: 3, Txs: []TxState{{TxID: 1, LastLSN: 8}, {TxID: 2, LastLSN: 18}}}.Encode()
	body, err := DecodeBody(Record{Type: TypeCheckpoint, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	for i := range data {
		data[i] = 0xFF
	}
	got := body.(Checkpoint)
	if got.RedoLSN != 8 || got.NextTxID != 3 || len(got.Txs) != 2 || got.Txs[0] != (TxState{TxID: 1, LastLSN: 8}) || got.Txs[1] != (TxState{TxID: 2, LastLSN: 18}) {
		t.Errorf("the result changed with the data: %+v", got)
	}
}

// TestDecodeCheckpointNoTx : a checkpoint without transaction decodes to a body
// with no transaction (nil or empty, both are fine), never to an error.
func TestDecodeCheckpointNoTx(t *testing.T) {
	body, err := DecodeBody(NewRecord(0, InvalidLSN, Checkpoint{RedoLSN: 8, NextTxID: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if got := body.(Checkpoint); len(got.Txs) != 0 {
		t.Errorf("Txs = %+v, want none", got.Txs)
	}
}

// TestDecodeCheckpointHugeCount : a count of billions with no data after it is an
// ErrBadBody, and does not allocate for the count (it would be 64 GB).
func TestDecodeCheckpointHugeCount(t *testing.T) {
	data := make([]byte, checkpointHeaderSize)
	data[16], data[17], data[18], data[19] = 0xFF, 0xFF, 0xFF, 0xFF
	allocs := testing.AllocsPerRun(10, func() {
		_, err := DecodeBody(Record{Type: TypeCheckpoint, Data: data})
		if !errors.Is(err, ErrBadBody) {
			t.Errorf("err = %v, want ErrBadBody", err)
		}
	})
	if allocs > 20 {
		t.Errorf("%v allocations for a body that is refused: the count was trusted", allocs)
	}
}

// TestCheckpointInTheLog : a checkpoint belongs to no transaction. The log takes
// it with the TxID 0 and gives it back as it was.
func TestCheckpointInTheLog(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	want := Checkpoint{RedoLSN: FirstLSN, NextTxID: 4, Txs: []TxState{{TxID: 3, LastLSN: FirstLSN}}}
	lsn, err := l.Append(NewRecord(0, InvalidLSN, want))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(lsn); err != nil {
		t.Fatal(err)
	}
	recs := readLog(t, l, FirstLSN)
	if len(recs) != 1 || recs[0].LSN != lsn || recs[0].TxID != 0 || recs[0].Type != TypeCheckpoint {
		t.Fatalf("records = %+v, want one Checkpoint at LSN %d with TxID 0", recs, lsn)
	}
	got, err := DecodeBody(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !sameBody(got, want) {
		t.Errorf("DecodeBody = %+v, want %+v", got, want)
	}
}
