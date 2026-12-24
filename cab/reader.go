package cab

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"iter"
	"math"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// The fixed sizes of [MS-CAB] 2.
const (
	headerSize = 36
	folderSize = 8
	fileSize   = 16

	maxString        = 255   // bytes of a cabinet or disk name
	maxName          = 256   // bytes of a file name
	maxHeaderReserve = 60000 // cbCFHeader
	maxFolderSize    = 0x7FFF8000
)

// The values of iFolder that mark a continued file ([MS-CAB] 2.3).
const (
	fromPrevious = 0xFFFD
	toNext       = 0xFFFE
	prevAndNext  = 0xFFFF
)

// The bits of Header.Flags.
const (
	FlagPreviousCabinet uint16 = 1 << 0 // the cabinet is not the first of its set
	FlagNextCabinet     uint16 = 1 << 1 // the cabinet is not the last of its set
	FlagReserve         uint16 = 1 << 2 // reserved areas are present
)

// Header is what the cabinet header says.
type Header struct {
	VersionMajor, VersionMinor uint8
	Flags                      uint16
	SetID                      uint16 // shared by the cabinets of a set
	Index                      uint16 // of this cabinet in its set, from 0
	CabinetSize                int64  // as declared; not checked
	FilesOffset                int64  // of the file table
	FolderCount, FileCount     int

	// The neighbouring cabinets of a set and their disks; empty without the
	// flag. The bytes are decoded as ISO 8859-1.
	PreviousCabinet, PreviousDisk string
	NextCabinet, NextDisk         string

	Reserve           []byte // the application's area in the header
	FolderReserveSize int    // bytes reserved in each folder record
	DataReserveSize   int    // bytes reserved in each data block
}

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits       Limits
	skipChecksum bool
	decodeName   func([]byte) string
}

// WithLimits sets the limits. The default is the zero Limits.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithoutChecksum stops the reader from verifying the checksums of data blocks.
// Sizes and the compressed data are still checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.skipChecksum = true }
}

// WithNameDecoder sets how file names not marked as UTF-8 are decoded. The
// default is ISO 8859-1.
func WithNameDecoder(decode func([]byte) string) ReaderOption {
	return func(c *readerConfig) { c.decodeName = decode }
}

// Reader reads a cabinet. Its methods, and reads of different or the same
// entries, may run concurrently.
type Reader struct {
	src    core.Source
	cfg    readerConfig
	closer io.Closer

	header  Header
	folders []Folder
	entries []*Entry

	mu     sync.Mutex
	idle   []*decoder      // decoders that keep their place in a folder
	broken map[int]failure // folders whose content failed to decode
}

// NewReader opens the cabinet in the first size bytes of r, reading its header
// and its tables. Data blocks are read when files are.
func NewReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return NewReaderContext(context.Background(), r, size, opts...)
}

// NewReaderContext is NewReader, stopping with ctx's error when ctx is done.
func NewReaderContext(ctx context.Context, r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	cr := &Reader{src: core.Source{R: r, Size: size, Format: formatName}}
	for _, o := range opts {
		o(&cr.cfg)
	}
	if err := cr.load(ctx); err != nil {
		return nil, err
	}
	return cr, nil
}

// OpenBytes opens a cabinet held in memory. b must not change while the Reader
// or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) (*Reader, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)), opts...)
}

// OpenFile opens the cabinet in the named file. Close releases the file.
func OpenFile(path string, opts ...ReaderOption) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var r *Reader
	info, err := f.Stat()
	if err == nil {
		r, err = NewReader(f, info.Size(), opts...)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	r.closer = f
	return r, nil
}

// Probe reports whether r starts like a cabinet: the signature and major
// version 1. It does not check the rest; unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	if r == nil || size < headerSize {
		return false
	}
	var h [headerSize]byte
	src := core.Source{R: r, Size: size, Format: formatName}
	return src.ReadFull(h[:], 0, "a header") == nil && string(h[:4]) == "MSCF" && h[25] == 1
}

// Close releases the file opened by OpenFile; for other readers it does
// nothing: the source belongs to the caller.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	return r.closer.Close()
}

// Header returns what the cabinet header says. Its Reserve is the Reader's own
// and must not be changed.
func (r *Reader) Header() Header { return r.header }

// Folders returns the folder table. The Reserve slices are the Reader's own and
// must not be changed.
func (r *Reader) Folders() []Folder {
	return append([]Folder(nil), r.folders...)
}

// Entries iterates over the files in the order of the file table, duplicates
// included. It can be called again. The errors of this package's Reader are all
// found when it is opened; the error of the pair is always nil.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		for _, e := range r.entries {
			if !yield(e, nil) {
				return
			}
		}
	}
}

func formatError(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected}
}

// input reads the header and tables in order.
type input struct {
	r    *bufio.Reader
	off  int64
	size int64
	err  error // the first failure; reads after it return zeros
}

func (in *input) fail(err error) {
	if in.err == nil {
		in.err = err
	}
}

func (in *input) truncated(expected string) {
	in.fail(&FormatError{Format: formatName, Offset: in.size, Expected: expected, Err: io.ErrUnexpectedEOF})
}

// next returns the next n bytes, n at most the size of r's buffer; they are
// valid until the next read.
func (in *input) next(n int, expected string) []byte {
	if in.err == nil {
		p, err := in.r.Peek(n)
		if err == nil {
			in.r.Discard(n)
			in.off += int64(n)
			return p
		}
		if err == io.EOF {
			in.truncated(expected)
		}
		in.fail(err)
	}
	return make([]byte, n)
}

// text reads a zero-terminated string of at most limit bytes, without the zero.
func (in *input) text(limit int, expected string) []byte {
	var s []byte
	for in.err == nil {
		c := in.next(1, expected)[0]
		if c == 0 {
			break
		}
		if len(s) == limit {
			in.fail(formatError(in.off-1, "", expected))
		}
		s = append(s, c)
	}
	return s
}

func le16(p []byte) uint16 { return uint16(p[0]) | uint16(p[1])<<8 }
func le32(p []byte) uint32 { return uint32(le16(p)) | uint32(le16(p[2:]))<<16 }

func (r *Reader) section(off int64) input {
	return input{r: bufio.NewReaderSize(io.NewSectionReader(r.src.R, off, r.src.Size-off), 1<<16),
		off: off, size: r.src.Size}
}

// load reads the header, the folder table and the file table ([MS-CAB] 2.1 to
// 2.3).
func (r *Reader) load(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.src.Size < 0 {
		return formatError(-1, "", "a size that is not negative")
	}
	in := r.section(0)
	h := in.next(headerSize, "a cabinet header of 36 bytes")
	if in.err != nil {
		return in.err
	}
	if string(h[:4]) != "MSCF" {
		return formatError(0, "", "the signature MSCF")
	}
	hd := &r.header
	hd.CabinetSize, hd.FilesOffset = int64(le32(h[8:])), int64(le32(h[16:]))
	hd.VersionMinor, hd.VersionMajor = h[24], h[25]
	folders, files := int(le16(h[26:])), int(le16(h[28:]))
	hd.FolderCount, hd.FileCount = folders, files
	hd.Flags, hd.SetID, hd.Index = le16(h[30:]), le16(h[32:]), le16(h[34:])
	if hd.VersionMajor != 1 {
		return formatError(25, "", "major version 1")
	}
	if err := core.CheckEntries(r.cfg.limits, formatName, uint64(files)); err != nil {
		return err
	}

	if hd.Flags&FlagReserve != 0 {
		p := in.next(4, "the sizes of the reserved areas")
		n := int(le16(p))
		hd.FolderReserveSize, hd.DataReserveSize = int(p[2]), int(p[3])
		if in.err == nil && n > maxHeaderReserve {
			return formatError(in.off-4, "", "a header reserve of at most 60000 bytes")
		}
		if n > 0 && in.err == nil {
			hd.Reserve = bytes.Clone(in.next(n, "the header reserve"))
		}
	}
	names := func() (string, string) {
		cabinet := latin1(in.text(maxString, "a cabinet name of at most 255 bytes and a zero"))
		return cabinet, latin1(in.text(maxString, "a disk name of at most 255 bytes and a zero"))
	}
	if hd.Flags&FlagPreviousCabinet != 0 {
		hd.PreviousCabinet, hd.PreviousDisk = names()
	}
	if hd.Flags&FlagNextCabinet != 0 {
		hd.NextCabinet, hd.NextDisk = names()
	}

	// The table is checked against the input before anything is allocated.
	record := folderSize + hd.FolderReserveSize
	if in.err == nil && int64(folders)*int64(record) > r.src.Size-in.off {
		in.truncated("the folder table")
	}
	if in.err != nil {
		return in.err
	}
	r.folders = make([]Folder, folders)
	for i := range r.folders {
		p := in.next(record, "a folder record")
		if in.err != nil {
			return in.err
		}
		f := &r.folders[i]
		f.DataOffset, f.Blocks = int64(le32(p)), int(le16(p[4:]))
		f.TypeCompress = le16(p[6:])
		f.Method = Method(f.TypeCompress & 15)
		if f.Method == LZX {
			f.WindowBits = int(f.TypeCompress >> 8 & 31)
		}
		if hd.FolderReserveSize > 0 {
			f.Reserve = bytes.Clone(p[folderSize:])
		}
	}

	if hd.FilesOffset < in.off || hd.FilesOffset > r.src.Size {
		return formatError(16, "", "a file table that follows the folder table inside the cabinet")
	}
	return r.loadFiles(ctx, files)
}

func (r *Reader) loadFiles(ctx context.Context, files int) error {
	in := r.section(r.header.FilesOffset)
	// A record is at least 17 bytes, which bounds what a count can promise.
	r.entries = make([]*Entry, 0, min(int64(files), (r.src.Size-r.header.FilesOffset)/(fileSize+1)))
	var total int64
	again := redecoding{ctx: ctx, r: r}
	for i := range files {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		start := in.off
		p := in.next(fileSize, "a file record")
		if in.err != nil {
			return in.err
		}
		e := &Entry{r: r, Size: int64(le32(p)), FolderOffset: int64(le32(p[4:])), RawFolder: le16(p[8:]),
			Date: le16(p[10:]), Time: le16(p[12:]), Attributes: Attributes(le16(p[14:]))}
		e.RawName = in.text(maxName, "a file name of at most 256 bytes and a zero")
		if in.err != nil {
			return in.err
		}
		if err := core.CheckNameLength(r.cfg.limits, formatName, len(e.RawName)); err != nil {
			return err
		}
		e.Name = r.decodeName(e.RawName, e.Attributes)
		if err := core.CheckName(Limits{MaxNameLength: Unlimited, MaxNameDepth: r.cfg.limits.MaxNameDepth},
			formatName, e.Name); err != nil {
			return err
		}
		e.Modified = fromDOS(e.Date, e.Time)

		switch e.RawFolder {
		case fromPrevious:
			e.Continuation = FromPrevious
		case toNext:
			e.Continuation, e.Folder = ToNext, len(r.folders)-1
		case prevAndNext:
			e.Continuation = FromPreviousToNext
		default:
			e.Folder = int(e.RawFolder)
		}
		if e.Folder < 0 || e.Folder >= len(r.folders) {
			return formatError(start+8, e.Name, "the index of a folder in the folder table")
		}
		if e.Continuation == NotContinued {
			held := min(int64(r.folders[e.Folder].Blocks)*blockSize, maxFolderSize)
			if e.FolderOffset+e.Size > held {
				return formatError(start, e.Name, "a file inside the data its folder can hold")
			}
		}
		if err := core.AddSize(r.cfg.limits, formatName, e.Name, uint64(e.Size), &total); err != nil {
			return err
		}
		if e.Continuation == NotContinued {
			if err := again.add(e); err != nil {
				return err
			}
		}
		r.entries = append(r.entries, e)
	}
	return nil
}

// redecoding counts what reading the files in the order they are listed can
// make a Reader decompress beyond the files themselves. A folder is one
// compressed stream: a small cabinet that lists its files backwards, or skips
// about in it, would cost far more than it holds. MaxTotalSize bounds the
// count, for the cabinet as a whole.
//
// The files are followed with one position, however many folders a Reader
// keeps open; it starts at the head of the first file's folder. A file at or
// after the position in the same folder adds the bytes skipped to reach it. Any
// other starts a new pass over its folder, which decodes each block at most once
// and is paid for as it starts: its offset, or 1024 bytes for each data block of
// the folder if that is more, so that blocks holding next to nothing still count.
//
// A block can also take long to decode for what it holds. Every pass adds the
// compressed size of its folder's blocks to a second count; what that has beyond
// passFree times the cabinet's length counts core.ReworkWeight times. So a
// cabinet can be read a few times over in any order, but no more.
type redecoding struct {
	ctx    context.Context
	r      *Reader
	folder int
	end    int64 // of the last file counted; 0 before the first
	sum    int64

	passes     int
	first      int     // the folder of the first pass
	compressed int64   // of the blocks passed over, all passes together
	sizes      []int64 // of each folder's blocks, plus 1; 0 until read
}

// passFree is how many times a cabinet's length may be passed over for free.
const passFree = 4

// blockCost is what a new pass counts for each data block of its folder.
const blockCost = 1024

// add counts a file whose content is all in this cabinet. Empty files cost
// nothing and leave the position alone.
func (d *redecoding) add(e *Entry) error {
	if e.Size == 0 {
		return nil
	}
	pass := d.end == 0
	if pass {
		d.folder = e.Folder // the position starts at the head of the first folder read
	}
	if e.Folder == d.folder && e.FolderOffset >= d.end {
		d.sum += e.FolderOffset - d.end
	} else {
		d.sum += max(e.FolderOffset, int64(d.r.folders[e.Folder].Blocks)*blockCost)
		pass = true
	}
	d.folder, d.end = e.Folder, e.FolderOffset+e.Size
	limit := core.Resolve(d.r.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
	if limit == math.MaxInt64 {
		return nil
	}
	// The sum is checked first: it bounds how many block headers are read.
	if pass && d.sum <= limit {
		if err := d.pass(e.Folder); err != nil {
			return err
		}
	}
	total := d.sum + core.ReworkWeight*max(0, d.compressed-passFree*d.r.src.Size)
	if total > limit {
		return &LimitError{Format: formatName, Entry: e.Name, Limit: "MaxTotalSize", Max: limit, Value: total}
	}
	return nil
}

// pass adds a pass over a folder to the compressed count. One pass alone cannot
// exceed the cabinet, so the first is not measured until there is a second.
func (d *redecoding) pass(folder int) error {
	d.passes++
	if d.passes == 1 {
		d.first = folder
		return nil
	}
	if d.passes == 2 {
		if err := d.measure(d.first); err != nil {
			return err
		}
	}
	return d.measure(folder)
}

// measure adds the compressed size of a folder's data blocks, as far as they
// lie inside the cabinet and declare a size that can be decoded to.
func (d *redecoding) measure(folder int) error {
	if d.sizes == nil {
		d.sizes = make([]int64, len(d.r.folders))
	}
	if d.sizes[folder] == 0 {
		f := &d.r.folders[folder]
		reserve := int64(d.r.header.DataReserveSize)
		off, sum := f.DataOffset, int64(0)
		var h [blockHeaderSize]byte
		for i := range f.Blocks {
			if i%1024 == 0 {
				if err := d.ctx.Err(); err != nil {
					return err
				}
			}
			if off > d.r.src.Size-blockHeaderSize {
				break
			}
			if err := d.r.src.ReadFull(h[:], off, "a data block header"); err != nil {
				return err
			}
			n, content := int64(le16(h[4:])), le16(h[6:])
			if content == 0 || content > blockSize {
				break
			}
			off += blockHeaderSize + reserve + n
			if off > d.r.src.Size {
				break
			}
			sum += n
		}
		d.sizes[folder] = sum + 1
	}
	d.compressed += d.sizes[folder] - 1
	return nil
}

func latin1(b []byte) string {
	var s strings.Builder
	s.Grow(len(b))
	for _, c := range b {
		s.WriteRune(rune(c))
	}
	return s.String()
}

func (r *Reader) decodeName(raw []byte, a Attributes) string {
	var name string
	switch {
	case a&AttrUTF8 != 0:
		name = string(raw)
		if !utf8.ValidString(name) {
			name = strings.ToValidUTF8(name, "\uFFFD")
		}
	case r.cfg.decodeName != nil:
		name = r.cfg.decodeName(raw)
	default:
		name = latin1(raw)
	}
	return strings.ReplaceAll(name, `\`, "/")
}

// fromDOS reads an MS-DOS date and time as UTC. An impossible value gives the
// zero time.
func fromDOS(date, clock uint16) time.Time {
	y, mo, d := int(date>>9)+1980, time.Month(date>>5&15), int(date&31)
	h, mi, s := int(clock>>11), int(clock>>5&63), int(clock&31)*2
	if mo < 1 || mo > 12 || d < 1 || h > 23 || mi > 59 || s > 59 {
		return time.Time{}
	}
	t := time.Date(y, mo, d, h, mi, s, 0, time.UTC)
	if t.Day() != d {
		return time.Time{} // a day the month does not have
	}
	return t
}
