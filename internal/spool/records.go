package spool

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
)

// SyncStep is how much a file is written before it is synced. Pages that were
// written and not yet synced count against a container's memory limit and can
// only be reclaimed after they reach the disk, so a file of a gigabyte is synced
// in steps and never holds more than this many dirty bytes.
const SyncStep = 32 << 20

// File is a file written in buffered pieces and synced every SyncStep bytes.
type File struct {
	f       *os.File
	w       *bufio.Writer
	since   int64
	written int64
}

// Create makes the file at path, failing if it exists.
func Create(path string) (*File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &File{f: f, w: bufio.NewWriterSize(f, 1<<20)}, nil
}

// Wrap writes to f, which the caller opened and keeps: Close syncs and closes it.
func Wrap(f *os.File) *File { return &File{f: f, w: bufio.NewWriterSize(f, 1<<20)} }

// WrapAt is Wrap for writing at the offset off, whatever the file's own position.
func WrapAt(f *os.File, off int64) *File {
	return &File{f: f, w: bufio.NewWriterSize(io.NewOffsetWriter(f, off), 1<<20)}
}

// Flush writes what is buffered to the file, without syncing.
func (f *File) Flush() error { return f.w.Flush() }

// Write implements io.Writer.
func (f *File) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	f.written += int64(n)
	f.since += int64(n)
	if err == nil && f.since >= SyncStep {
		err = f.syncSoon()
	}
	return n, err
}

// syncSoon flushes the buffer and syncs the file, so that no more than SyncStep
// bytes are ever waiting to reach the disk.
func (f *File) syncSoon() error {
	f.since = 0
	if err := f.w.Flush(); err != nil {
		return err
	}
	return f.f.Sync()
}

// Written is how many bytes have been written.
func (f *File) Written() int64 { return f.written }

// Close flushes, syncs and closes the file.
func (f *File) Close() error {
	err := f.w.Flush()
	if err == nil {
		err = f.f.Sync()
	}
	if cerr := f.f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Abort closes the file without keeping the error.
func (f *File) Abort() { f.f.Close() }

// MaxRecord is the longest record the files hold. A listing is a few kilobytes;
// the limit only keeps a damaged length prefix from asking for gigabytes.
const MaxRecord = 64 << 20

// CRCSize is the length of the checksum that ends every record.
const CRCSize = 4

// readChunk is how much of a long record is read before the buffer grows again,
// so that a length that is larger than what the file holds costs no more memory
// than the file does.
const readChunk = 1 << 20

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// ErrChecksum says a record's bytes do not match the checksum written with it.
var ErrChecksum = errors.New("spool: a record does not match its checksum")

// WriteRecord writes one record: its length as a uvarint, its bytes, and a
// CRC-32 (Castagnoli) of the bytes, so that a damaged temporary file is found
// when it is read and never published.
func WriteRecord(w io.Writer, b []byte) error {
	if len(b) > MaxRecord {
		return fmt.Errorf("spool: a record of %d bytes is over the limit of %d", len(b), MaxRecord)
	}
	var hdr [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(hdr[:], uint64(len(b)))
	if _, err := w.Write(hdr[:n]); err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	var sum [CRCSize]byte
	binary.LittleEndian.PutUint32(sum[:], crc32.Checksum(b, crcTable))
	_, err := w.Write(sum[:])
	return err
}

// ParseRecord returns the bytes of the record held whole in b (length, bytes and
// checksum, as WriteRecord wrote it), after checking the length and the
// checksum. It is for reading one record by its offset.
func ParseRecord(b []byte) ([]byte, error) {
	size, k := binary.Uvarint(b)
	if k <= 0 || size > MaxRecord || uint64(len(b)-k) != size+CRCSize {
		return nil, fmt.Errorf("%w: the record has the wrong length", ErrShort)
	}
	payload := b[k : k+int(size)]
	if binary.LittleEndian.Uint32(b[k+int(size):]) != crc32.Checksum(payload, crcTable) {
		return nil, ErrChecksum
	}
	return payload, nil
}

// RecordReader reads the records WriteRecord wrote.
type RecordReader struct {
	r   *bufio.Reader
	buf []byte
}

// NewRecordReader reads records from r with a buffer of size bytes.
func NewRecordReader(r io.Reader, size int) *RecordReader {
	return &RecordReader{r: bufio.NewReaderSize(r, size)}
}

// ErrShort says a record file ends inside a record.
var ErrShort = errors.New("spool: the file ends inside a record")

// Next returns the next record, valid until the next call. A clean end of the
// file is io.EOF; a file cut inside a record is ErrShort.
func (r *RecordReader) Next() ([]byte, error) {
	n, err := binary.ReadUvarint(r.r)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("%w: %v", ErrShort, err)
	}
	if n > MaxRecord {
		return nil, fmt.Errorf("%w: a record of %d bytes", ErrShort, n)
	}
	b := r.buf[:0]
	for uint64(len(b)) < n {
		step := min(n-uint64(len(b)), readChunk)
		if uint64(cap(b)-len(b)) < step {
			grown := make([]byte, len(b), max(2*cap(b), len(b)+int(step)))
			copy(grown, b)
			b = grown
		}
		got, err := io.ReadFull(r.r, b[len(b):len(b)+int(step)])
		b = b[:len(b)+got]
		if err != nil {
			r.buf = b[:0]
			return nil, fmt.Errorf("%w: %v", ErrShort, err)
		}
	}
	r.buf = b[:0]
	var sum [CRCSize]byte
	if _, err := io.ReadFull(r.r, sum[:]); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrShort, err)
	}
	if binary.LittleEndian.Uint32(sum[:]) != crc32.Checksum(b, crcTable) {
		return nil, ErrChecksum
	}
	return b, nil
}
