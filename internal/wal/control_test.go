package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// controlBytes builds a control file by hand, from the layout of control.go, so
// that the tests do not depend on WriteControl to know what is in the file.
func controlBytes(lsn uint64) []byte {
	return controlBytesWithMagic(controlMagic, lsn)
}

// controlBytesWithMagic is controlBytes with another magic, and the checksum that
// goes with it: only the magic is wrong.
func controlBytesWithMagic(magic string, lsn uint64) []byte {
	b := []byte(magic)
	b = binary.LittleEndian.AppendUint64(b, lsn)
	b = binary.LittleEndian.AppendUint32(b, crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli)))
	return b
}

func writeRaw(t *testing.T, dir string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, controlFileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readRaw(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, controlFileName))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestControlLayout : the exact content of the file.
func TestControlLayout(t *testing.T) {
	dir := t.TempDir()
	if err := WriteControl(dir, 0x1122334455667788); err != nil {
		t.Fatal(err)
	}
	got := readRaw(t, dir)
	if len(got) != controlFileSize {
		t.Fatalf("the file has %d bytes, want %d", len(got), controlFileSize)
	}
	if want := controlBytes(0x1122334455667788); !bytes.Equal(got, want) {
		t.Errorf("file = % x, want % x", got, want)
	}
	if string(got[:8]) != "MONECTL1" || got[8] != 0x88 || got[15] != 0x11 {
		t.Errorf("magic or little endian LSN wrong: % x", got[:16])
	}
}

// TestControlRoundTrip : what is written is read back.
func TestControlRoundTrip(t *testing.T) {
	for _, lsn := range []LSN{FirstLSN, 9, 4096, 1 << 32, 1<<64 - 1} {
		dir := t.TempDir()
		if err := WriteControl(dir, lsn); err != nil {
			t.Fatalf("WriteControl(%d): %v", lsn, err)
		}
		got, err := ReadControl(dir)
		if err != nil || got != lsn {
			t.Errorf("ReadControl = %d, %v, want %d, nil", got, err, lsn)
		}
	}
}

// TestControlAbsent : no file is not an error, it is a log without checkpoint.
func TestControlAbsent(t *testing.T) {
	got, err := ReadControl(t.TempDir())
	if err != nil || got != InvalidLSN {
		t.Errorf("ReadControl = %d, %v, want InvalidLSN, nil", got, err)
	}
}

// TestControlOverwrite : the last value wins, and nothing else stays in the
// directory (no temporary file).
func TestControlOverwrite(t *testing.T) {
	dir := t.TempDir()
	for _, lsn := range []LSN{100, 5000, 200} {
		if err := WriteControl(dir, lsn); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadControl(dir); err != nil || got != lsn {
			t.Fatalf("ReadControl = %d, %v, want %d", got, err, lsn)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != controlFileName {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the directory holds %v, want only %s", names, controlFileName)
	}
}

// TestControlBadLSN : the LSN of a record is at least FirstLSN. Nothing is
// written for another one, and the previous value stays.
func TestControlBadLSN(t *testing.T) {
	dir := t.TempDir()
	for _, lsn := range []LSN{InvalidLSN, 1, FirstLSN - 1} {
		if err := WriteControl(dir, lsn); !errors.Is(err, ErrBadLSN) {
			t.Errorf("WriteControl(%d) = %v, want ErrBadLSN", lsn, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, controlFileName)); !os.IsNotExist(err) {
		t.Errorf("a control file was created: %v", err)
	}
	if err := WriteControl(dir, 500); err != nil {
		t.Fatal(err)
	}
	if err := WriteControl(dir, InvalidLSN); !errors.Is(err, ErrBadLSN) {
		t.Fatalf("err = %v, want ErrBadLSN", err)
	}
	if got, err := ReadControl(dir); err != nil || got != 500 {
		t.Errorf("ReadControl = %d, %v, want the previous value 500", got, err)
	}
}

// TestControlCorrupt : anything that is not what WriteControl writes is an
// ErrCorrupt. Recovery must stop, not start from the beginning of the log as if
// there was no checkpoint (the segments before may be gone).
func TestControlCorrupt(t *testing.T) {
	good := controlBytes(4096)
	flip := func(i int) []byte {
		b := bytes.Clone(good)
		b[i] ^= 0x01
		return b
	}
	cases := map[string][]byte{
		"empty":                      {},
		"one byte":                   {'M'},
		"truncated":                  good[:controlFileSize-1],
		"too long":                   append(bytes.Clone(good), 0),
		"bad magic":                  flip(0),
		"bad magic, last":            flip(7),
		"lsn changed":                flip(9),
		"checksum changed":           flip(controlFileSize - 1),
		"all zero":                   make([]byte, controlFileSize),
		"lsn 0, good crc":            controlBytes(0),
		"lsn 7, good crc":            controlBytes(7),
		"another magic":              append([]byte("MONEWAL1"), good[8:]...),
		"magic of the log, good crc": controlBytesWithMagic(Magic, 4096),
		"magic v2, good crc":         controlBytesWithMagic("MONECTL2", 4096),
		"text":                       []byte("this is not a control file"),
	}
	for name, data := range cases {
		dir := t.TempDir()
		writeRaw(t, dir, data)
		if got, err := ReadControl(dir); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: ReadControl = %d, %v, want ErrCorrupt", name, got, err)
		}
	}
}

// TestControlUnreadable : an error of the file system is returned as it is, not
// taken for "no checkpoint".
func TestControlUnreadable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, controlFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ReadControl(dir)
	if err == nil {
		t.Fatalf("ReadControl = %d, nil, want an error", got)
	}
	if errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v: a file system error is not a corrupt file", err)
	}
}

// TestControlTmpIgnored : the file of a WriteControl that crashed (the content
// written, not yet renamed) is not the control file. And the next WriteControl
// overwrites it.
func TestControlTmpIgnored(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, controlTmpName)
	if err := os.WriteFile(tmp, controlBytes(9999), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadControl(dir); err != nil || got != InvalidLSN {
		t.Fatalf("ReadControl with only a tmp file = %d, %v, want InvalidLSN, nil", got, err)
	}
	if err := os.WriteFile(tmp, []byte("garbage of a crash"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteControl(dir, 777); err != nil {
		t.Fatalf("WriteControl with a stale tmp file: %v", err)
	}
	if got, err := ReadControl(dir); err != nil || got != 777 {
		t.Errorf("ReadControl = %d, %v, want 777", got, err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("the tmp file is still there: %v", err)
	}
}

// TestControlKeepsOldOnFailure : when the new file cannot be written, the
// previous control file is unchanged.
func TestControlKeepsOldOnFailure(t *testing.T) {
	dir := t.TempDir()
	if err := WriteControl(dir, 300); err != nil {
		t.Fatal(err)
	}
	// The tmp name is a directory: the new content cannot be written there.
	if err := os.Mkdir(filepath.Join(dir, controlTmpName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteControl(dir, 400); err == nil {
		t.Fatal("WriteControl succeeded although it cannot write its temporary file")
	}
	if got, err := ReadControl(dir); err != nil || got != 300 {
		t.Errorf("ReadControl = %d, %v, want the old value 300", got, err)
	}
}

// TestControlNoDirectory : writing in a directory that does not exist is an
// error, it does not create it.
func TestControlNoDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	if err := WriteControl(dir, 100); err == nil {
		t.Error("WriteControl in a missing directory succeeded")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory was created: %v", err)
	}
}

// TestControlNextToTheLog : the control file lives in the directory of the log,
// and the log does not take it for a segment: Open, Append and reading work as
// before, and neither Open nor the log touches the file.
func TestControlNextToTheLog(t *testing.T) {
	dir := t.TempDir()
	if err := WriteControl(dir, FirstLSN); err != nil {
		t.Fatal(err)
	}
	l := mustOpen(t, dir, 0)
	recs := appendSamples(t, l, 5)
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, l, FirstLSN); len(got) != len(recs) {
		t.Errorf("%d records read, want %d", len(got), len(recs))
	}
	if got, err := ReadControl(dir); err != nil || got != FirstLSN {
		t.Errorf("ReadControl = %d, %v, want %d: the log changed the control file", got, err, FirstLSN)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	again := mustOpen(t, dir, 0)
	if got := readLog(t, again, FirstLSN); len(got) != len(recs) {
		t.Errorf("after a reopen: %d records, want %d", len(got), len(recs))
	}
	if names := segments(t, dir); len(names) != 1 {
		t.Errorf("segments = %v, want one: the control file is not a segment", names)
	}
}

// TestLogDir : the directory that Open was given, as it was given.
func TestLogDir(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir, 0)
	if got := l.Dir(); got != dir {
		t.Errorf("Dir() = %q, want %q", got, dir)
	}
	// it is the directory of the control file: what WriteControl writes there is
	// what ReadControl finds through the log
	if err := WriteControl(l.Dir(), FirstLSN); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadControl(dir); err != nil || got != FirstLSN {
		t.Errorf("ReadControl = %d, %v, want %d", got, err, FirstLSN)
	}
}
