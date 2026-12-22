package zstd

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"

	"recursiveai.org/go/onearchive/internal/core"
)

// The seekable format (Zstandard Seekable Format 0.1.0) is a series of
// ordinary frames followed by a skippable frame, the seek table, that lists
// their compressed and decompressed sizes.
const (
	// SeekTableMagic is the magic number of the seek table's skippable frame.
	SeekTableMagic = 0x184D2A5E
	// SeekableMagic is the number a seekable file ends with.
	SeekableMagic uint32 = 0x8F92EAB1
	// SeekTableHeaderSize is the length of the magic number and frame size that
	// start a seek table.
	SeekTableHeaderSize = 8
	// SeekTableFooterSize is the length of the footer at the end of a seek
	// table: the number of frames, a descriptor and SeekableMagic.
	SeekTableFooterSize = 9

	// DefaultMaxSeekFrames is the most frames a seek table may list unless
	// Limits.MaxEntries says otherwise.
	DefaultMaxSeekFrames = 4 << 20
	// DefaultMaxSeekFrameSize is the most content a seek table may give one
	// frame unless Limits.MaxEntrySize says otherwise.
	DefaultMaxSeekFrameSize = 256 << 20
)

const (
	seekChecksumFlag = 0x80
	seekReservedBits = 0x7C
	minFrameSize     = 8 // an empty skippable frame
	seekFormat       = "zstd-seekable"
)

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

// SeekFooter is what the last SeekTableFooterSize bytes of a seekable file say
// about its seek table.
type SeekFooter struct {
	Frames     int
	Checksums  bool
	Descriptor byte
	EntrySize  int   // bytes of the table for each frame: 8, or 12 with checksums
	TableSize  int64 // bytes of the whole seek table frame
}

// SeekTable is the index of a seekable file. It is immutable and safe for
// concurrent use.
type SeekTable struct {
	compressed []int64 // where each frame starts, and where the last ends
	content    []int64 // the same for the content
	sums       []uint32
	checksums  bool
}

// Len returns the number of frames.
func (t *SeekTable) Len() int { return len(t.compressed) - 1 }

// Frame returns frame i, from 0 to Len()-1; it panics outside that range.
func (t *SeekTable) Frame(i int) SeekFrame {
	f := SeekFrame{
		CompressedOffset: t.compressed[i],
		CompressedSize:   t.compressed[i+1] - t.compressed[i],
		Offset:           t.content[i],
		Size:             t.content[i+1] - t.content[i],
	}
	if t.checksums {
		f.Checksum = t.sums[i]
	}
	return f
}

// Find returns the index of the frame that holds the content byte at offset, or
// -1 if the content has no such byte.
func (t *SeekTable) Find(offset int64) int {
	if offset < 0 || offset >= t.Size() {
		return -1
	}
	// The first frame that ends beyond offset; empty frames end at it or before.
	return sort.Search(t.Len(), func(i int) bool { return t.content[i+1] > offset })
}

// HasChecksums reports whether the table holds a checksum for each frame.
func (t *SeekTable) HasChecksums() bool { return t.checksums }

// Size returns the length of the content of all frames.
func (t *SeekTable) Size() int64 { return t.content[t.Len()] }

// CompressedSize returns the length of all frames, the seek table not included.
func (t *SeekTable) CompressedSize() int64 { return t.compressed[t.Len()] }

// EncodedLen returns the length of the seek table frame.
func (t *SeekTable) EncodedLen() int { return seekTableLen(t.Len(), t.checksums) }

// AppendTo appends the seek table frame to dst.
func (t *SeekTable) AppendTo(dst []byte) []byte {
	b := SeekTableBuilder{checksums: t.checksums}
	for i := range t.Len() {
		f := t.Frame(i)
		b.add(uint32(f.CompressedSize), uint32(f.Size), f.Checksum)
	}
	return b.Append(dst)
}

func seekEntrySize(checksums bool) int {
	if checksums {
		return 12
	}
	return 8
}

func seekTableLen(frames int, checksums bool) int {
	return SeekTableHeaderSize + frames*seekEntrySize(checksums) + SeekTableFooterSize
}

// maxBuilderFrames is what the 32-bit size of a skippable frame can hold.
func maxBuilderFrames(checksums bool) int {
	return int(min(uint64(math.MaxUint32-SeekTableFooterSize)/uint64(seekEntrySize(checksums)), math.MaxInt32))
}

// SeekTableBuilder gathers the frames of a seekable file and encodes their seek
// table. SeekableWriter uses one; it is for files whose frames are written some
// other way.
type SeekTableBuilder struct {
	entries   []byte
	checksums bool
}

// NewSeekTableBuilder returns an empty builder of a table with a checksum for
// each frame, or without.
func NewSeekTableBuilder(checksums bool) *SeekTableBuilder {
	return &SeekTableBuilder{checksums: checksums}
}

// Add lists the next frame: its compressed size, the length of its content, and
// the low 32 bits of the XXH64 of its content, which a table without checksums
// ignores. The sizes must fit in 32 bits.
func (b *SeekTableBuilder) Add(compressedSize, size int64, checksum uint32) error {
	if compressedSize < 0 || compressedSize > math.MaxUint32 || size < 0 || size > math.MaxUint32 {
		return errors.New("zstd: frame size does not fit a seek table")
	}
	if b.Len() >= maxBuilderFrames(b.checksums) {
		return errors.New("zstd: too many frames for a seek table")
	}
	b.add(uint32(compressedSize), uint32(size), checksum)
	return nil
}

func (b *SeekTableBuilder) add(compressed, size, checksum uint32) {
	b.entries = binary.LittleEndian.AppendUint32(b.entries, compressed)
	b.entries = binary.LittleEndian.AppendUint32(b.entries, size)
	if b.checksums {
		b.entries = binary.LittleEndian.AppendUint32(b.entries, checksum)
	}
}

// Len returns the number of frames added.
func (b *SeekTableBuilder) Len() int { return len(b.entries) / seekEntrySize(b.checksums) }

// EncodedLen returns the length of the seek table frame for the frames added.
func (b *SeekTableBuilder) EncodedLen() int { return seekTableLen(b.Len(), b.checksums) }

// Append appends the seek table frame to dst.
func (b *SeekTableBuilder) Append(dst []byte) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, SeekTableMagic)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(b.entries)+SeekTableFooterSize))
	dst = append(dst, b.entries...)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(b.Len()))
	var descriptor byte
	if b.checksums {
		descriptor = seekChecksumFlag
	}
	dst = append(dst, descriptor)
	return binary.LittleEndian.AppendUint32(dst, SeekableMagic)
}

// Reset forgets the frames added.
func (b *SeekTableBuilder) Reset() { b.entries = b.entries[:0] }

// parseSeekFooter reads the footer of a file of size bytes.
func parseSeekFooter(b []byte, size int64, limits Limits) (SeekFooter, error) {
	var f SeekFooter
	at := size - SeekTableFooterSize
	if binary.LittleEndian.Uint32(b[5:]) != SeekableMagic {
		return f, seekError(size-4, "the seekable format magic number")
	}
	f.Descriptor = b[4]
	if f.Descriptor&seekReservedBits != 0 {
		return f, seekError(at+4, "no reserved bit in the seek table descriptor")
	}
	f.Checksums = f.Descriptor&seekChecksumFlag != 0
	f.EntrySize = seekEntrySize(f.Checksums)
	frames := binary.LittleEndian.Uint32(b)
	if max := core.Resolve(limits.MaxEntries, DefaultMaxSeekFrames); max != math.MaxInt64 && int64(frames) > max {
		return f, &LimitError{Format: seekFormat, Limit: "MaxEntries", Max: max, Value: int64(frames)}
	}
	f.TableSize = 8 + int64(frames)*int64(f.EntrySize) + SeekTableFooterSize
	if f.TableSize > size || f.TableSize > math.MaxInt || uint64(frames) > math.MaxInt32 {
		return f, seekError(at, "a number of frames whose table fits in the file")
	}
	f.Frames = int(frames)
	return f, nil
}

// ReadSeekFooter reads the footer of the seekable file of size bytes in r. The
// options' Limits.MaxEntries bounds the number of frames.
func ReadSeekFooter(r io.ReaderAt, size int64, opts ...ReaderOption) (SeekFooter, error) {
	cfg := newReaderConfig(opts)
	return readSeekFooter(r, size, cfg.limits)
}

func readSeekFooter(r io.ReaderAt, size int64, limits Limits) (SeekFooter, error) {
	if size < int64(seekTableLen(0, false)) {
		return SeekFooter{}, seekError(max(size, 0), "a seek table, which takes 17 bytes or more")
	}
	var b [SeekTableFooterSize]byte
	if err := readFull(r, b[:], size-SeekTableFooterSize); err != nil {
		return SeekFooter{}, err
	}
	return parseSeekFooter(b[:], size, limits)
}

// readFull fills b from offset off of r.
func readFull(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		return &FormatError{Format: seekFormat, Offset: off + int64(n), Expected: "more of the file", Err: io.ErrUnexpectedEOF}
	}
	return err
}

// readSection reads n bytes at off, allocating as they arrive.
func readSection(r io.ReaderAt, off, n int64) ([]byte, error) {
	const chunk = 1 << 20
	var b []byte
	for int64(len(b)) < n {
		k := int(min(n-int64(len(b)), int64(max(chunk, len(b)))))
		b = slices.Grow(b, k)
		if err := readFull(r, b[len(b):len(b)+k], off+int64(len(b))); err != nil {
			return nil, err
		}
		b = b[:len(b)+k]
	}
	return b, nil
}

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
	f, err := readSeekFooter(r, size, limits)
	if err != nil {
		return nil, err
	}
	b, err := readSection(r, size-f.TableSize, f.TableSize-SeekTableFooterSize)
	if err != nil {
		return nil, err
	}
	return parseSeekTable(b, f, size, limits)
}

// ParseSeekTable is ReadSeekTable for a seek table frame that is already in
// memory, of a file of fileSize bytes. table holds exactly that frame.
func ParseSeekTable(table []byte, fileSize int64, opts ...ReaderOption) (*SeekTable, error) {
	cfg := newReaderConfig(opts)
	n := int64(len(table))
	if n < int64(seekTableLen(0, false)) || n > fileSize {
		return nil, seekError(0, "a seek table of 17 bytes or more, no longer than the file")
	}
	f, err := parseSeekFooter(table[n-SeekTableFooterSize:], fileSize, cfg.limits)
	if err != nil {
		return nil, err
	}
	if f.TableSize != n {
		return nil, seekError(fileSize-SeekTableFooterSize, "a number of frames that fits the table")
	}
	return parseSeekTable(table[:n-SeekTableFooterSize], f, fileSize, cfg.limits)
}

// parseSeekTable reads the table frame up to its footer.
func parseSeekTable(b []byte, f SeekFooter, size int64, limits Limits) (*SeekTable, error) {
	at := size - f.TableSize // where the table starts
	if binary.LittleEndian.Uint32(b) != SeekTableMagic {
		return nil, seekError(at, "the magic number of a seek table frame")
	}
	if int64(binary.LittleEndian.Uint32(b[4:])) != f.TableSize-8 {
		return nil, seekError(at+4, "a frame size that fits the number of frames, "+strconv.Itoa(f.Frames))
	}
	maxSize := core.Resolve(limits.MaxEntrySize, DefaultMaxSeekFrameSize)
	t := &SeekTable{
		compressed: make([]int64, f.Frames+1),
		content:    make([]int64, f.Frames+1),
		checksums:  f.Checksums,
	}
	if f.Checksums {
		t.sums = make([]uint32, f.Frames)
	}
	for i := range f.Frames {
		e := b[8+i*f.EntrySize:]
		c, d := int64(binary.LittleEndian.Uint32(e)), int64(binary.LittleEndian.Uint32(e[4:]))
		entry := at + 8 + int64(i*f.EntrySize)
		if c < minFrameSize {
			return nil, seekError(entry, "a compressed frame size of 8 or more")
		}
		if d > maxSize {
			return nil, &LimitError{Format: seekFormat, Limit: "MaxEntrySize", Max: maxSize, Value: d}
		}
		t.compressed[i+1] = t.compressed[i] + c
		t.content[i+1] = t.content[i] + d
		if f.Checksums {
			t.sums[i] = binary.LittleEndian.Uint32(e[8:])
		}
	}
	if t.CompressedSize() != at {
		return nil, seekError(at, "frames that fill the file up to the seek table")
	}
	return t, nil
}
