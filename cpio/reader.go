package cpio

import (
	"bytes"
	"context"
	"io"
	"iter"
	"math"
	"os"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits                               Limits
	optionalTrailer, noLinks, noChecksum bool
}

// WithLimits sets the limits. The default is the zero Limits. Names and sizes
// are checked when an entry's header is read, before the entry is returned.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithOptionalTrailer accepts input that ends between two entries without the
// "TRAILER!!!" entry that marks the end of an archive, empty input included. By
// default that is reported as truncation.
func WithOptionalTrailer() ReaderOption {
	return func(c *readerConfig) { c.optionalTrailer = true }
}

// WithoutLinkContent leaves hard-linked names stored without data empty. By
// default, when the source can be read at any offset, such a name is given the
// content stored with another name of its file, which takes one pass over the
// headers.
func WithoutLinkContent() ReaderOption {
	return func(c *readerConfig) { c.noLinks = true }
}

// WithoutChecksum does not check the sums of a crc archive. By default the sum
// of a regular file is checked when its content is read from start to end, and
// a mismatch is a ChecksumError from the read that reaches the end.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.noChecksum = true }
}

// Entry is an entry of an archive being read.
type Entry struct {
	Header
	// Format is the form of the archive.
	Format Format
	// StoredMode is the stored mode, file type bits included.
	StoredMode int64
	// Offset is where the entry's header starts and DataOffset where the data
	// stored with it starts.
	Offset, DataOffset int64
	// StoredSize is the number of data bytes stored with the entry: the length
	// of a symbolic link's target, and zero for a hard-linked name without data.
	StoredSize int64
	// Checksum is the stored sum field of newc and crc, which newc does not use.
	Checksum uint32
	// LinkStub says that the entry is a hard-linked name stored without data,
	// and FromLaterLink that Size and the content come from another name.
	LinkStub, FromLaterLink bool

	reader  *Reader
	content stream.Content
}

// Reader reads an archive from front to back. Offsets, in entries and errors,
// count from where the input was when reading started.
//
// Next, Entries and the content of entries of a source that cannot seek must
// be used by one goroutine at a time.
type Reader struct {
	cfg    readerConfig
	src    stream.Source
	closer io.Closer

	format         Format
	dataEnd, pad   int64 // of the current entry
	entries, total int64
	err            error

	links   map[inode]link // of the look-ahead and of entries read
	scanned bool

	header [newcHeaderLen]byte
}

type inode struct{ devMajor, devMinor, ino int64 }

type link struct {
	off, size int64
	check     uint32
}

// NewReader returns a Reader of the archive that starts at r's current
// position. Nothing is read until the first call to Next.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	cr := &Reader{src: stream.New(r, formatName)}
	for _, o := range opts {
		o(&cr.cfg)
	}
	return cr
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
	r := NewReader(f, opts...)
	r.closer = f
	return r, nil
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

// Format returns the form of the archive, FormatUnknown before Next has read a
// header.
func (r *Reader) Format() Format { return r.format }

// Next returns the next entry, or io.EOF after the last one; what follows the
// trailer is not read. What is left of the previous entry's content is passed
// over. An error other than io.EOF is final.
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
		r.err = err
		r.src.SetCurrent(-1)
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

func (r *Reader) next(ctx context.Context) (*Entry, error) {
	if err := r.src.Start(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.src.SetCurrent(-1)
	if err := r.src.SkipTo(ctx, r.dataEnd, ""); err != nil {
		return nil, err
	}
	if err := r.src.SkipPadding(r.pad); err != nil {
		return nil, err
	}
	r.pad = 0

	off := r.src.Pos()
	b := r.header[:]
	n, err := r.src.Fill(b[:magicLen])
	if err != nil {
		return nil, err
	}
	if n == 0 && r.cfg.optionalTrailer {
		return nil, io.EOF
	}
	// The old binary form starts with 0o070707 as a 16-bit number.
	if r.format == FormatUnknown && n >= 2 && (b[0] == 0xC7 && b[1] == 0x71 || b[0] == 0x71 && b[1] == 0xC7) {
		return nil, &UnsupportedError{Format: formatName, Feature: "the old binary format"}
	}
	if n < magicLen {
		return nil, r.src.Truncated(r.src.Pos(), "", "a header or the trailer")
	}
	f := magicOf(b[:magicLen])
	if f == FormatUnknown || r.format != FormatUnknown && f != r.format {
		return nil, r.src.Invalid(off, "", "the magic of a cpio header, the same in all entries")
	}
	r.format = f
	b = b[:headerLen(f)]
	if err := r.src.ReadFull(b[magicLen:], "", "a header"); err != nil {
		return nil, err
	}
	h, ok := parseFields(f, b)
	if !ok {
		return nil, r.src.Invalid(off, "", "digits in every header field")
	}
	if h.nameSize < 1 {
		return nil, r.src.Invalid(off, "", "a name")
	}
	// The trailer's name is read whatever the limit on names.
	if h.nameSize != int64(len(trailerName))+1 {
		if err := r.checkLength(h.nameSize - 1); err != nil {
			return nil, err
		}
	}
	name, err := r.src.ReadData(ctx, h.nameSize, "", "an entry name")
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(name, 0) != len(name)-1 {
		return nil, r.src.Invalid(off, "", "a name ended by its only NUL")
	}
	name = name[:len(name)-1]
	dataOff := int64(len(b)) + h.nameSize
	dataOff += off + padding(f, dataOff)
	if string(name) == trailerName {
		return nil, io.EOF
	}
	if err := core.CheckNameLength(r.cfg.limits, formatName, len(name)); err != nil {
		return nil, err
	}
	if err := r.src.SkipTo(ctx, dataOff, ""); err != nil {
		return nil, err
	}

	e := &Entry{Format: f, StoredMode: h.mode, Offset: off, DataOffset: dataOff, StoredSize: h.size,
		Checksum: uint32(h.check), reader: r}
	e.RawName, e.Name = name, stream.DecodeName(name)
	if err := core.CheckName(r.cfg.limits, formatName, e.Name); err != nil {
		return nil, err
	}
	if err := core.CheckEntries(r.cfg.limits, formatName, uint64(r.entries)+1); err != nil {
		return nil, err
	}
	r.entries++
	if e.Type = typeOf(h.mode); e.Type == 0 {
		return nil, r.src.Invalid(off, e.Name, "a file type in the mode")
	}
	e.UnixMode = h.mode & 0o7777
	if e.UnixMode == 0 {
		e.UnixMode = NoPermissions
	}
	e.UID, e.GID, e.Inode, e.NLink = h.uid, h.gid, h.ino, h.nlink
	e.Modified = time.Unix(h.mtime, 0).UTC()
	e.FSMajor, e.FSMinor = h.devMajor, h.devMinor
	if e.Type == TypeChar || e.Type == TypeBlock {
		e.DevMajor, e.DevMinor = h.rdevMajor, h.rdevMinor
	}
	r.dataEnd, r.pad = dataOff+h.size, padding(f, h.size)

	e.content = stream.Content{Entry: e.Name, Off: dataOff}
	switch e.Type {
	case TypeSymlink:
		if err := r.checkLength(h.size); err != nil {
			return nil, err
		}
		target, err := r.src.ReadData(ctx, h.size, e.Name, "a link target")
		if err != nil {
			return nil, err
		}
		e.RawLinkname, e.Linkname = target, stream.DecodeName(target)
	case TypeReg:
		e.Size = h.size
		if f == FormatCRC && !r.cfg.noChecksum {
			e.content.Sum = &e.Checksum
		}
		if f != FormatODC && h.nlink > 1 {
			key := inode{h.devMajor, h.devMinor, h.ino}
			if h.size == 0 {
				e.LinkStub = true
				l, ok := r.lookUp(ctx, key)
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if ok {
					e.FromLaterLink, e.Size = true, l.size
					e.content.Off = l.off
					if e.content.Sum != nil {
						sum := l.check
						e.content.Sum = &sum
					}
				} else {
					e.content.Sum = nil
				}
			} else {
				r.addLink(key, link{dataOff, h.size, e.Checksum})
			}
		}
		if err := core.AddSize(r.cfg.limits, formatName, e.Name, uint64(e.Size), &r.total); err != nil {
			return nil, err
		}
		r.src.SetCurrent(dataOff)
	}
	e.content.Size = e.Size
	return e, nil
}

// checkLength checks the length of a name or link target before it is read.
func (r *Reader) checkLength(n int64) error {
	// No limit lets through more than a slice holds.
	if n > math.MaxInt32 {
		return &LimitError{Format: formatName, Limit: "MaxNameLength", Max: math.MaxInt32, Value: n}
	}
	return core.CheckNameLength(r.cfg.limits, formatName, int(n))
}

func (r *Reader) addLink(key inode, l link) {
	if r.cfg.noLinks {
		return
	}
	if _, ok := r.links[key]; !ok {
		if r.links == nil {
			r.links = make(map[inode]link)
		}
		r.links[key] = l
	}
}

// lookUp returns where the data of a hard-linked file is. It needs a source
// that can be read at any offset.
func (r *Reader) lookUp(ctx context.Context, key inode) (link, bool) {
	ra, size := r.src.At()
	if r.cfg.noLinks || ra == nil {
		return link{}, false
	}
	if !r.scanned {
		r.scanned = true
		r.scan(ctx, ra, size)
	}
	l, ok := r.links[key]
	return l, ok
}

// scan passes over the headers once and notes where hard-linked files have
// their data. It stops at the first header it cannot take: reading forward
// reports what is wrong there.
func (r *Reader) scan(ctx context.Context, ra io.ReaderAt, size int64) {
	var b [newcHeaderLen]byte
	off := int64(0)
	for n := uint64(1); ctx.Err() == nil && core.CheckEntries(r.cfg.limits, formatName, n) == nil; n++ {
		m := headerLen(r.format)
		if _, err := ra.ReadAt(b[:m], off); err != nil && err != io.EOF || size-off < int64(m) {
			return
		}
		if magicOf(b[:magicLen]) != r.format {
			return
		}
		h, ok := parseFields(r.format, b[:m])
		if !ok || h.nameSize < 1 {
			return
		}
		dataOff := int64(m) + h.nameSize
		dataOff += off + padding(r.format, dataOff)
		end := dataOff + h.size
		if end > size {
			return
		}
		if h.nameSize == int64(len(trailerName))+1 {
			var name [len(trailerName)]byte
			if _, err := ra.ReadAt(name[:], off+int64(m)); err != nil && err != io.EOF || string(name[:]) == trailerName {
				return
			}
		}
		if typeOf(h.mode) == TypeReg && h.nlink > 1 && h.size > 0 {
			r.addLink(inode{h.devMajor, h.devMinor, h.ino}, link{dataOff, h.size, uint32(h.check)})
		}
		off = end + padding(r.format, h.size)
	}
}

// Open returns the entry's content, which is empty for anything but a regular
// file.
//
// When the archive's source is an io.ReaderAt and an io.Seeker, any entry can
// be opened at any time, each call gives an independent reader that is also an
// io.Seeker, and readers may be used concurrently. Otherwise only the entry
// last returned by Next can be opened, its content can be read once, and the
// next call to Next ends it; other calls fail with ErrUnsupported.
//
// The caller closes the result. Closing it does not close the source.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads fail with ctx's error once ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	if e.reader == nil {
		return nil, &UnsupportedError{Format: formatName, Entry: e.Name, Feature: "content of an Entry that no Reader returned"}
	}
	return e.reader.src.Open(ctx, e.content)
}

// Append appends the entry's whole content to dst and returns the extended
// slice, under the rules of Open. On error it returns dst as it was passed.
func (e *Entry) Append(dst []byte) ([]byte, error) {
	return e.AppendContext(context.Background(), dst)
}

// AppendContext is Append, stopping with ctx's error when ctx is done.
func (e *Entry) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	rc, err := e.OpenContext(ctx)
	if err != nil {
		return dst, err
	}
	defer rc.Close()
	return stream.Append(dst, rc, e.content.Size)
}

// Probe reports whether the archive held in the first size bytes of r starts
// with the magic of newc, crc or odc. Unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	var b [magicLen]byte
	if size < magicLen {
		return false
	}
	n, _ := r.ReadAt(b[:], 0)
	return n == magicLen && magicOf(b[:]) != FormatUnknown
}
