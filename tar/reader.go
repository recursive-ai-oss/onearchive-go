package tar

import (
	"bytes"
	"context"
	"io"
	"iter"
	"maps"
	"math"
	"os"
	"strings"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

const blockSize = 512

// The defaults of the reader options.
const (
	defaultMaxExtendedHeader = 1 << 20
	defaultMaxGlobalHeader   = 64 << 10
	defaultMaxSparseRegions  = 100_000
	globalCopies             = 64
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits      Limits
	optionalEnd bool
	ignoreZeros bool
	maxExtended int64
	maxGlobal   int64
	maxSparse   int64
}

// WithLimits sets the limits. The default is the zero Limits. Names and sizes
// are checked when an entry's header is read, before the entry is returned.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithOptionalEnd accepts input that ends between two entries without the zero
// block that marks the end of an archive, empty input included. By default
// that is reported as truncation.
func WithOptionalEnd() ReaderOption {
	return func(c *readerConfig) { c.optionalEnd = true }
}

// WithIgnoreZeros reads on past zero blocks to the end of the input, so that
// concatenated archives are read as one (GNU tar --ignore-zeros). By default
// the first zero block ends the archive and what follows is not read.
func WithIgnoreZeros() ReaderOption {
	return func(c *readerConfig) { c.ignoreZeros = true }
}

// WithMaxExtendedHeaderSize bounds the pax extended headers and GNU long names
// in front of one entry, in bytes of their data taken together. Zero means the
// default of 1 MiB, a negative value no limit.
func WithMaxExtendedHeaderSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxExtended = n }
}

// WithMaxGlobalHeaderSize bounds one pax global header, and the keys and values
// of the global records in force, in bytes. Zero means the default of 64 KiB, a
// negative value no limit. Entries keep the records in force for them, and the
// copies made when the records change between entries may add up to 64 times
// this bound. Global records are looked at again for every entry, so a large
// bound lets a small archive cost much time.
func WithMaxGlobalHeaderSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxGlobal = n }
}

// WithMaxSparseRegions bounds the regions of one sparse file. Zero means the
// default of 100,000, a negative value no limit.
func WithMaxSparseRegions(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxSparse = n }
}

// Reader reads an archive from front to back. Offsets, in entries and errors,
// count from where the input was when reading started.
//
// Next, Entries and the content of entries of a source that cannot seek must
// be used by one goroutine at a time.
type Reader struct {
	cfg    readerConfig
	src    io.Reader
	closer io.Closer

	started bool
	seeker  io.Seeker   // nil if the source cannot seek
	ra      io.ReaderAt // nil unless entries can be opened in any order
	base    int64       // source position of offset 0
	size    int64       // input length from base, if seeker != nil

	pos       int64 // offset of the next byte of src
	stored    int64 // content bytes of the current entry
	left, pad int64 // of those, and of its padding, not yet consumed
	current   *Entry
	sawZero   bool
	err       error

	entries, total int64
	hidden         int64 // what headers and maps count against MaxTotalSize
	free           int64 // bytes of them the entry being read may still take

	global       map[string]string
	globalShared bool // an Entry holds global; copy before changing it
	globalBytes  int64
	copied       int64 // size of all copies made of global

	block [blockSize]byte
}

// NewReader returns a Reader of the archive that starts at r's current
// position. Nothing is read until the first call to Next.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	tr := &Reader{src: r}
	for _, o := range opts {
		o(&tr.cfg)
	}
	return tr
}

// OpenBytes returns a Reader of the archive in b, which must not change while
// the Reader or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) *Reader {
	return NewReader(bytes.NewReader(b), opts...)
}

// OpenFile returns a Reader of the archive in the named file. Close releases
// the file.
func OpenFile(path string, opts ...ReaderOption) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	tr := NewReader(f, opts...)
	tr.closer = f
	return tr, nil
}

// Close releases the file opened by OpenFile. For other readers it does
// nothing: the source belongs to the caller.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	c := r.closer
	r.closer = nil
	return c.Close()
}

// Next returns the next entry, or io.EOF after the last one. What is left of
// the previous entry's content is passed over. An error other than io.EOF is
// final.
func (r *Reader) Next() (*Entry, error) {
	return r.NextContext(context.Background())
}

// NextContext is Next, stopping with ctx's error when ctx is done. A cancelled
// Reader cannot be used further.
func (r *Reader) NextContext(ctx context.Context) (*Entry, error) {
	if r.err != nil {
		return nil, r.err
	}
	e, err := r.next(ctx)
	if err != nil {
		r.err, r.current = err, nil
		return nil, err
	}
	return e, nil
}

// Entries iterates over the entries in archive order, duplicates included, as
// Next does: it does not rewind, and continues after the last entry returned.
// An error ends the iteration and comes with a nil Entry.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		for {
			e, err := r.Next()
			if err == io.EOF {
				return
			}
			if !yield(e, err) || err != nil {
				return
			}
		}
	}
}

// GlobalRecords returns a copy of the pax global records in force at the
// position reached.
func (r *Reader) GlobalRecords() map[string]string {
	return maps.Clone(r.global)
}

// start finds out what the source can do.
func (r *Reader) start() error {
	r.started = true
	s, ok := r.src.(io.Seeker)
	if !ok {
		return nil
	}
	cur, err := s.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil // a pipe
	}
	end, err := s.Seek(0, io.SeekEnd)
	if err != nil {
		return nil
	}
	if _, err := s.Seek(cur, io.SeekStart); err != nil {
		return err
	}
	// Devices report a length of zero, which says nothing about their content.
	if end <= cur {
		return nil
	}
	r.seeker, r.base, r.size = s, cur, end-cur
	r.ra, _ = r.src.(io.ReaderAt)
	return nil
}

func (r *Reader) formatError(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected}
}

func (r *Reader) truncated(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected, Err: io.ErrUnexpectedEOF}
}

// readFull fills p from the source; an early end is a truncation.
func (r *Reader) readFull(p []byte, expected string) error {
	n, err := io.ReadFull(r.src, p)
	r.pos += int64(n)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return r.truncated(r.pos, "", expected)
	}
	return err
}

// skip passes over n bytes of the source.
func (r *Reader) skip(ctx context.Context, n int64) error {
	if r.seeker != nil {
		if n > r.size-r.pos {
			return r.truncated(r.size, "", "entry content")
		}
		if _, err := r.seeker.Seek(n, io.SeekCurrent); err != nil {
			return err
		}
		r.pos += n
		return nil
	}
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, err := io.CopyN(io.Discard, r.src, min(n, 1<<20))
		r.pos += m
		n -= m
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return r.truncated(r.pos, "", "entry content")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// padding returns the bytes that fill n out to a whole number of blocks.
func padding(n int64) int64 { return -n & (blockSize - 1) }

// pending collects what the headers in front of an entry say about it.
type pending struct {
	records            []record // of pax extended headers, in order
	pax                bool
	longName, longLink []byte
	bytes              int64 // data of the headers so far
	offset             int64 // of the first of them
}

func (p *pending) any() bool { return p.pax || p.longName != nil || p.longLink != nil }

func (r *Reader) next(ctx context.Context) (*Entry, error) {
	if !r.started {
		if err := r.start(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.current = nil
	if err := r.skip(ctx, r.left); err != nil {
		return nil, err
	}
	r.left = 0
	if err := r.skip(ctx, r.pad); err != nil {
		return nil, err
	}
	r.pad = 0

	p := pending{offset: -1}
	r.free = hiddenFree
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		off := r.pos
		n, err := io.ReadFull(r.src, r.block[:])
		r.pos += int64(n)
		switch {
		case err == io.EOF:
			if !p.any() && (r.cfg.optionalEnd || r.sawZero) {
				return nil, io.EOF
			}
			return nil, r.truncated(off, "", "a header or the end of archive")
		case err == io.ErrUnexpectedEOF:
			return nil, r.truncated(r.pos, "", "a header block")
		case err != nil:
			return nil, err
		}
		if r.block == [blockSize]byte{} {
			if p.any() {
				return nil, r.formatError(off, "", "the entry an extended header describes")
			}
			if !r.cfg.ignoreZeros {
				return nil, io.EOF
			}
			r.sawZero = true
			continue
		}
		r.sawZero = false
		if !validChecksum(&r.block) {
			return nil, r.formatError(off, "", "a valid header checksum")
		}
		size, ok := parseNumber(r.block[124:136])
		if !ok || size < 0 {
			return nil, r.formatError(off, "", "a size")
		}
		switch flag := r.block[156]; flag {
		case 'x', 'X', 'L', 'K':
			if p.offset < 0 {
				p.offset = off
			}
			if err := r.checkSize("MaxExtendedHeaderSize", r.cfg.maxExtended, defaultMaxExtendedHeader, p.bytes, size); err != nil {
				return nil, err
			}
			p.bytes += size
			if err := r.countHeader(size); err != nil {
				return nil, err
			}
			data, err := r.readData(ctx, size)
			if err != nil {
				return nil, err
			}
			switch flag {
			case 'L':
				p.longName = cString(data)
			case 'K':
				p.longLink = cString(data)
			default:
				p.pax = true
				if p.records, ok = parseRecords(p.records, data); !ok {
					return nil, r.formatError(off, "", "pax records")
				}
			}
		case 'g':
			if err := r.readGlobal(ctx, off, size); err != nil {
				return nil, err
			}
		case 'V': // volume label
			if err := r.skip(ctx, size); err != nil {
				return nil, err
			}
			if err := r.skip(ctx, padding(size)); err != nil {
				return nil, err
			}
		case 'M':
			return nil, &UnsupportedError{Format: formatName, Feature: "multi-volume archives"}
		default:
			if p.offset < 0 {
				p.offset = off
			}
			return r.entry(ctx, &p, off, size)
		}
	}
}

// Extended headers and sparse maps are no entry's content, so no size limit
// sees them: they can compress a thousandfold and cost far more to parse than
// content does to copy. Each entry has hiddenFree bytes of them free, which is
// room for long names and ordinary attributes; every byte beyond counts
// hiddenWeight times against MaxTotalSize, apart from the content.
const (
	hiddenFree   = 2048
	hiddenWeight = 4
)

// countHeader counts an extended header of size bytes of data: its header
// block, the data and its padding.
func (r *Reader) countHeader(size int64) error {
	if size < math.MaxInt64-2*blockSize {
		size += blockSize + padding(size)
	}
	return r.countHidden(size)
}

// countHidden counts n bytes of headers or maps before they are read.
func (r *Reader) countHidden(n int64) error {
	free := min(n, r.free)
	r.free -= free
	n -= free
	limit := core.Resolve(r.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
	if limit == math.MaxInt64 {
		return nil
	}
	if n > (limit-r.hidden)/hiddenWeight {
		value := int64(math.MaxInt64)
		if n <= (math.MaxInt64-r.hidden)/hiddenWeight {
			value = r.hidden + n*hiddenWeight
		}
		return &LimitError{Format: formatName, Limit: "MaxTotalSize", Max: limit, Value: value}
	}
	r.hidden += n * hiddenWeight
	return nil
}

// checkSize checks that used+size stays within an option's bound.
func (r *Reader) checkSize(name string, option, def, used, size int64) error {
	maximum := core.Resolve(option, def)
	if size > maximum-used {
		return &LimitError{Format: formatName, Limit: name, Max: maximum, Value: core.Clamp(uint64(used) + uint64(size))}
	}
	return nil
}

// readData reads the data and padding of an extended header. The buffer grows
// as the data arrives, so a size the input does not back costs nothing.
func (r *Reader) readData(ctx context.Context, size int64) ([]byte, error) {
	if r.seeker != nil && size > r.size-r.pos {
		return nil, r.truncated(r.size, "", "extended header data")
	}
	var data []byte
	for int64(len(data)) < size {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n := int(min(size-int64(len(data)), 64<<10))
		data = append(data, make([]byte, n)...)
		if err := r.readFull(data[len(data)-n:], "extended header data"); err != nil {
			return nil, err
		}
	}
	return data, r.skip(ctx, padding(size))
}

func (r *Reader) readGlobal(ctx context.Context, off, size int64) error {
	if err := r.checkSize("MaxGlobalHeaderSize", r.cfg.maxGlobal, defaultMaxGlobalHeader, 0, size); err != nil {
		return err
	}
	if err := r.countHeader(size); err != nil {
		return err
	}
	data, err := r.readData(ctx, size)
	if err != nil {
		return err
	}
	records, ok := parseRecords(nil, data)
	if !ok {
		return r.formatError(off, "", "pax records")
	}
	for _, rec := range records {
		old, ok := r.global[rec.key]
		if old == rec.value && ok == (rec.value != "") {
			continue // nothing changes
		}
		if err := r.ownGlobal(); err != nil {
			return err
		}
		if ok {
			r.globalBytes -= int64(len(rec.key) + len(old))
			delete(r.global, rec.key)
		}
		if rec.value != "" {
			// Cloned, so that the header they came in is not held.
			r.global[strings.Clone(rec.key)] = strings.Clone(rec.value)
			r.globalBytes += int64(len(rec.key) + len(rec.value))
		}
	}
	return r.checkSize("MaxGlobalHeaderSize", r.cfg.maxGlobal, defaultMaxGlobalHeader, 0, r.globalBytes)
}

// ownGlobal makes r.global writable. Entries keep the map they were given, so a
// change after an entry needs a copy, and the copies are bounded in total: a
// small archive could otherwise make its reader hold any number of them.
func (r *Reader) ownGlobal() error {
	if r.global == nil {
		r.global = make(map[string]string)
	}
	if !r.globalShared {
		return nil
	}
	r.copied += r.globalBytes + 16*int64(len(r.global))
	maximum := core.Resolve(r.cfg.maxGlobal, defaultMaxGlobalHeader)
	if maximum <= math.MaxInt64/globalCopies && r.copied > maximum*globalCopies {
		return &LimitError{Format: formatName, Limit: "MaxGlobalHeaderSize", Max: maximum * globalCopies, Value: r.copied}
	}
	r.global, r.globalShared = maps.Clone(r.global), false
	return nil
}

// decodeName decodes stored bytes as UTF-8, or as Latin-1 if they are not.
func decodeName(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

// cString returns b up to its first NUL.
func cString(b []byte) []byte {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return b[:i]
	}
	return b
}

// Probe reports whether the archive held in the first size bytes of r looks
// like tar, from its first block; see ProbeBlock. Unreadable input is reported
// as false.
func Probe(r io.ReaderAt, size int64) bool {
	var b [blockSize]byte
	if size < blockSize {
		return false
	}
	n, _ := r.ReadAt(b[:], 0)
	return n == blockSize && ProbeBlock(b[:])
}

// ProbeBlock reports whether b, the start of a stream, begins with a tar
// header: its first 512 bytes carry the ustar magic (POSIX or GNU), or are a V7
// header with a correct checksum, a name, and numeric mode and size fields. It
// reports false for fewer than 512 bytes and for a block of zeros, which is
// also how an empty archive starts.
func ProbeBlock(b []byte) bool {
	if len(b) < blockSize {
		return false
	}
	h := (*[blockSize]byte)(b)
	if string(h[257:262]) == "ustar" {
		return true
	}
	if h[0] == 0 || !validChecksum(h) {
		return false
	}
	mode, ok := parseNumber(h[100:108])
	if !ok || mode < 0 {
		return false
	}
	size, ok := parseNumber(h[124:136])
	return ok && size >= 0
}
