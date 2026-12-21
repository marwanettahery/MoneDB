package replication

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// WriteRecord writes the frame of r (see the package documentation) in one call
// to w.Write, so that two frames written one after the other are never mixed
// when w is a connection. The LSN of r is sent as it is. It returns the error of
// w, if any.
func WriteRecord(w io.Writer, r wal.Record) error {
	buffer := make([]byte, 29+len(r.Data))
	binary.LittleEndian.PutUint64(buffer[0:8], uint64(r.LSN))
	buffer[8] = byte(r.Type)
	binary.LittleEndian.PutUint64(buffer[9:17], r.TxID)
	binary.LittleEndian.PutUint64(buffer[17:25], uint64(r.PrevLSN))
	binary.LittleEndian.PutUint32(buffer[25:29], uint32(len(r.Data)))
	copy(buffer[29:], r.Data)
	_, err := w.Write(buffer)
	return err
}

// ReadRecord reads one frame from r and returns its record, LSN included. It
// returns io.EOF when r ends before the first byte of a frame (the normal end of
// a stream), io.ErrUnexpectedEOF when it ends inside a frame, ErrBadFrame for a
// frame that cannot be one (type 0, length of Data above wal.MaxDataSize: checked
// before anything of that length is allocated), and the error of r otherwise.
// The Data of the record is owned by the caller.
func ReadRecord(r io.Reader) (wal.Record, error) {
	header := make([]byte, 29)
	if _, err := io.ReadFull(r, header); err != nil {
		return wal.Record{}, err
	}
	dataLen := binary.LittleEndian.Uint32(header[25:29])
	if header[8] == 0 || dataLen > wal.MaxDataSize {
		return wal.Record{}, ErrBadFrame
	}
	data := make([]byte, dataLen)
	if _, err := io.ReadFull(r, data); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF // inside a frame: not the end of the stream
		}
		return wal.Record{}, err
	}
	return wal.Record{
		LSN:     wal.LSN(binary.LittleEndian.Uint64(header[0:8])),
		Type:    wal.Type(header[8]),
		TxID:    binary.LittleEndian.Uint64(header[9:17]),
		PrevLSN: wal.LSN(binary.LittleEndian.Uint64(header[17:25])),
		Data:    data,
	}, nil
}

// WriteStart writes the start of a replica: the LSN from which it wants the
// records (8 bytes, little endian).
func WriteStart(w io.Writer, from wal.LSN) error {
	buffer := make([]byte, 8)
	binary.LittleEndian.PutUint64(buffer, uint64(from))
	_, err := w.Write(buffer)
	return err

}

// ReadStart reads the start that WriteStart wrote. It returns io.EOF when r ends
// before the first byte, and io.ErrUnexpectedEOF when it ends inside the 8 bytes.
func ReadStart(r io.Reader) (wal.LSN, error) {
	buffer := make([]byte, 8)
	if _, err := io.ReadFull(r, buffer); err != nil {
		return 0, err
	}
	return wal.LSN(binary.LittleEndian.Uint64(buffer)), nil
}
