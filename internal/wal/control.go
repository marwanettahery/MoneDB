package wal

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
)

// This file is the control file of the log: the small file that tells recovery
// where the last checkpoint is, so that it does not have to read the log from
// its beginning to find it.
//
// It is the file controlFileName, in the directory of the log (next to the
// segments, which ignore it). It holds 20 bytes, little endian:
//
//	offset  size  field
//	0       8     controlMagic
//	8       8     the LSN of the last Checkpoint record
//	16      4     CRC-32C (Castagnoli) of the bytes [0, 16)
//
// It is replaced as a whole, never written in place: a crash must leave either
// the old file or the new one, never a mix.

// controlFileName is the name of the control file, in the directory of the log.
const controlFileName = "checkpoint.ctl"

// controlTmpName is the file that WriteControl writes before it renames it to
// controlFileName.
const controlTmpName = controlFileName + ".tmp"

// controlMagic is the first thing of the control file.
const controlMagic = "MONECTL1"

// controlFileSize is the size of the control file.
const controlFileSize = 20

// syncFile flushes the contents of path to stable storage.
func syncFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}

	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// WriteControl records lsn, the LSN of a Checkpoint record, as the last
// checkpoint of the log of dir. It replaces the previous one, atomically and
// durably: it writes the new content in controlTmpName (a file that is already
// there is overwritten), syncs it, renames it to controlFileName, then syncs the
// directory. When it returns nil, a crash does not bring back the old value.
//
// It returns ErrBadLSN, and writes nothing, when lsn is before FirstLSN (it is
// not the LSN of a record). Any other error is the one of the file system; the
// previous control file is then still there, unchanged.
func WriteControl(dir string, lsn LSN) error {
	if lsn < FirstLSN {
		return ErrBadLSN
	}
	data := make([]byte, controlFileSize)
	copy(data[0:8], []byte(controlMagic))
	binary.LittleEndian.PutUint64(data[8:16], uint64(lsn))
	checksum := crc32.Checksum(data[0:16], crc32.MakeTable(crc32.Castagnoli))
	binary.LittleEndian.PutUint32(data[16:20], checksum)

	tmpPath := filepath.Join(dir, controlTmpName)
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return err
	}
	if err := syncFile(tmpPath); err != nil {
		return err
	}

	controlPath := filepath.Join(dir, controlFileName)
	if err := os.Rename(tmpPath, controlPath); err != nil {
		return err
	}
	return syncDir(dir)

}

// ReadControl returns the LSN that WriteControl recorded in dir. It returns
// InvalidLSN and a nil error when there is no control file: the log has no
// checkpoint, recovery reads it from FirstLSN. A temporary file left by a
// WriteControl that crashed is not a control file: it is ignored.
//
// A control file that is not exactly what WriteControl writes (wrong size, wrong
// magic, wrong checksum, an LSN before FirstLSN) is an ErrCorrupt: recovery must
// not guess. Any other error is the one of the file system.
func ReadControl(dir string) (LSN, error) {
	data, err := os.ReadFile(filepath.Join(dir, controlFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return InvalidLSN, nil
		}
		return InvalidLSN, err
	}
	if len(data) != controlFileSize {
		return InvalidLSN, ErrCorrupt
	}
	if string(data[0:8]) != controlMagic {
		return InvalidLSN, ErrCorrupt
	}
	checksum := crc32.Checksum(data[0:16], crc32.MakeTable(crc32.Castagnoli))
	if checksum != binary.LittleEndian.Uint32(data[16:20]) {
		return InvalidLSN, ErrCorrupt
	}
	lsn := LSN(binary.LittleEndian.Uint64(data[8:16]))
	if lsn < FirstLSN {
		return InvalidLSN, ErrCorrupt
	}
	return lsn, nil
}
