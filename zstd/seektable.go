package zstd

import (
	"io"

	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// The bounds of a seek table (Zstandard Seekable Format 0.1.0).
const (
	// DefaultMaxSeekFrames is the most frames a seek table may list unless
	// Limits.MaxEntries says otherwise.
	DefaultMaxSeekFrames = zstdcore.DefaultMaxSeekFrames
	// DefaultMaxSeekFrameSize is the most content a seek table may give one
	// frame unless Limits.MaxEntrySize says otherwise.
	DefaultMaxSeekFrameSize = zstdcore.DefaultMaxSeekFrameSize
)

const seekFormat = "zstd-seekable"

func seekError(offset int64, expected string) error {
	return &FormatError{Format: seekFormat, Offset: offset, Expected: expected}
}

// SeekFrame is one frame of a seekable file, as its seek table lists it.
type SeekFrame struct {
	CompressedOffset int64 // where the frame starts in the file
	CompressedSize   int64
	Offset           int64  // where its content starts in the whole content
	Size             int64  // the length of its content
	Checksum         uint32 // the low 32 bits of the XXH64 of its content, if the table has checksums
}

// SeekTable is the index of a seekable file. It is immutable and safe for
// concurrent use. Package zstdcore has the parts that write one by hand.
type SeekTable struct{ t *zstdcore.SeekTable }

// Len returns the number of frames.
func (t *SeekTable) Len() int { return t.t.Len() }

// Frame returns frame i, from 0 to Len()-1; it panics outside that range.
func (t *SeekTable) Frame(i int) SeekFrame { return SeekFrame(t.t.Frame(i)) }

// Find returns the index of the frame that holds the content byte at offset, or
// -1 if the content has no such byte.
func (t *SeekTable) Find(offset int64) int { return t.t.Find(offset) }

// HasChecksums reports whether the table holds a checksum for each frame.
func (t *SeekTable) HasChecksums() bool { return t.t.HasChecksums() }

// Size returns the length of the content of all frames.
func (t *SeekTable) Size() int64 { return t.t.Size() }

// CompressedSize returns the length of all frames, the seek table not included.
func (t *SeekTable) CompressedSize() int64 { return t.t.CompressedSize() }

// ReadSeekTable reads the seek table of the seekable file of size bytes in r,
// and checks that the frames it lists fill the file up to the table. The
// options' Limits bound the number of frames (MaxEntries, DefaultMaxSeekFrames
// by default) and the content of each (MaxEntrySize, DefaultMaxSeekFrameSize).
// The frames themselves are not read.
func ReadSeekTable(r io.ReaderAt, size int64, opts ...ReaderOption) (*SeekTable, error) {
	cfg := newReaderConfig(opts)
	return readSeekTable(r, size, cfg.limits)
}

func readSeekTable(r io.ReaderAt, size int64, limits Limits) (*SeekTable, error) {
	t, err := zstdcore.ReadSeekTable(r, size, limits)
	if err != nil {
		return nil, err
	}
	return &SeekTable{t}, nil
}
