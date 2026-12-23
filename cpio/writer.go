package cpio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
)

// The defaults of the writer options.
const (
	DefaultBlockSize       = 512
	DefaultMaxBufferedSize = 64 << 20
)

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	format      Format
	blockSize   int
	maxBuffered int64
}

// WithFormat sets the form: FormatNewc (the default), FormatCRC or FormatODC.
// Any other value is reported by the first call that writes.
func WithFormat(f Format) WriterOption {
	return func(c *writerConfig) { c.format = f }
}

// WithBlockSize sets the size the archive is padded to a multiple of. The
// default is DefaultBlockSize; 1 adds no padding. A value below 1 is reported
// by the first call that writes.
func WithBlockSize(n int) WriterOption {
	return func(c *writerConfig) { c.blockSize = n }
}

// WithMaxBufferedSize bounds the content of one file that a crc Writer holds in
// memory, which it does when the content passes through Create, or through
// AddFrom from a source that cannot seek: the sum goes in front of it. Zero
// means DefaultMaxBufferedSize, a negative value no limit. Larger content is
// refused with an UnsupportedError.
func WithMaxBufferedSize(n int64) WriterOption {
	return func(c *writerConfig) { c.maxBuffered = n }
}

// Writer writes an archive, in the order of the calls, to output that need not
// seek. It is not safe for concurrent use. The same calls and options give the
// same bytes.
//
// One entry is written at a time: starting another, or closing the Writer,
// closes the one still open and reports its error. A Header passed to a method
// is neither changed nor retained.
type Writer struct {
	cfg     writerConfig
	out     stream.Output
	open    *entryWriter
	entries int64
	closed  bool
}

// NewWriter returns a Writer on w. Close must be called to end the archive.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	cw := &Writer{out: stream.Output{W: w}, cfg: writerConfig{blockSize: DefaultBlockSize}}
	for _, o := range opts {
		o(&cw.cfg)
	}
	if cw.cfg.format == FormatUnknown {
		cw.cfg.format = FormatNewc
	}
	switch {
	case cw.cfg.format > FormatODC:
		cw.out.Err = fmt.Errorf("cpio: there is no format %d: %w", cw.cfg.format, fs.ErrInvalid)
	case cw.cfg.blockSize < 1:
		cw.out.Err = fmt.Errorf("cpio: block size %d is not positive: %w", cw.cfg.blockSize, fs.ErrInvalid)
	}
	return cw
}

var errWriterClosed = errors.New("cpio: write to a closed writer or entry")

// Format returns the format the Writer writes.
func (w *Writer) Format() Format { return w.cfg.format }

// Create starts an entry whose content is then written to the result. A regular
// file takes exactly h.Size bytes, which go behind a header that states them;
// closing the result earlier is an error that leaves the archive unusable.
// Other entries take no content; a symbolic link stores h.Linkname.
//
// A name's trailing '/' is dropped. Sockets and hard links are refused with an
// UnsupportedError (see Header.Inode for links). A header that cannot be written
// is an ErrHeader and leaves the Writer usable.
func (w *Writer) Create(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	return w.create(h, h.Size, nil)
}

// Add writes a whole entry. The entry's size is len(data); h.Size is ignored.
// Only regular files may have data.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A Writer
// cancelled inside an entry cannot be used further.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) (err error) {
	defer w.mark(&err)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > 0 && h.kind() != TypeReg {
		return headerError(h, "only a regular file has content")
	}
	var sum uint32
	if w.cfg.format == FormatCRC {
		sum = byteSum(0, data)
	}
	e, err := w.create(h, int64(len(data)), &sum)
	if err != nil {
		return err
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return w.fail(err)
		}
		n := min(len(data), 1<<20)
		if _, err := e.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return e.Close()
}

// AddFrom writes a whole entry whose h.Size bytes of content are read from r;
// more that r holds is left unread. A crc Writer reads an r that is an
// io.Seeker twice, and buffers any other (see WithMaxBufferedSize).
func (w *Writer) AddFrom(h *Header, r io.Reader) error {
	return w.AddFromContext(context.Background(), h, r)
}

// AddFromContext is AddFrom, stopping with ctx's error when ctx is done. A
// Writer cancelled inside an entry cannot be used further.
func (w *Writer) AddFromContext(ctx context.Context, h *Header, r io.Reader) (err error) {
	defer w.mark(&err)
	if err := ctx.Err(); err != nil {
		return err
	}
	size := int64(0)
	if h.kind() == TypeReg {
		size = h.Size
	}
	var sum *uint32
	if s, ok := r.(io.Seeker); ok && w.cfg.format == FormatCRC && size > 0 && size <= 1<<32-1 {
		if at, err := s.Seek(0, io.SeekCurrent); err == nil {
			var sw sumWriter
			if err := stream.Copy(ctx, &sw, r, size); err != nil {
				return err
			}
			if _, err := s.Seek(at, io.SeekStart); err != nil {
				return err
			}
			sum = (*uint32)(&sw)
		}
	}
	e, err := w.create(h, size, sum)
	if err != nil {
		return err
	}
	var dst io.Writer = e
	var again sumWriter
	if sum != nil {
		dst = io.MultiWriter(e, &again)
	}
	if err := stream.Copy(ctx, dst, r, size); err != nil {
		return w.fail(err)
	}
	if sum != nil && uint32(again) != *sum {
		return w.fail(fmt.Errorf("cpio: entry %q changed between two reads", h.Name))
	}
	return e.Close()
}

// fail ends the Writer's use after an entry could not be completed.
func (w *Writer) fail(err error) error {
	if w.out.Err == nil {
		w.out.Err = err
	}
	w.open = nil
	return err
}

// Close writes the trailer and pads the archive to the block size. It does not
// close the underlying writer. Further calls return the same result.
func (w *Writer) Close() error {
	return w.CloseContext(context.Background())
}

// CloseContext is Close, stopping with ctx's error when ctx is done.
func (w *Writer) CloseContext(ctx context.Context) error {
	if w.closed {
		return w.out.Err
	}
	if err := w.finishEntry(); err != nil {
		return err
	}
	if w.out.Err != nil {
		return w.out.Err
	}
	if err := ctx.Err(); err != nil {
		return w.fail(err)
	}
	w.out.Write(w.encode(fields{nlink: 1}, trailerName))
	block := int64(w.cfg.blockSize)
	if err := w.out.Zeros((block - w.out.Written%block) % block); err != nil {
		return err
	}
	w.closed = true
	return nil
}

func (w *Writer) finishEntry() error {
	if w.open == nil {
		return nil
	}
	return w.open.Close()
}

func headerError(h *Header, reason string) error {
	return core.HeaderError("cpio", "entry %s: %s", strconv.Quote(h.Name), reason)
}

func unsupported(h *Header, feature string) error {
	return &UnsupportedError{Format: formatName, Entry: h.Name, Feature: feature}
}

// encode returns the header, the name, its NUL and the padding.
func (w *Writer) encode(f fields, name string) []byte {
	const hex = "0123456789ABCDEF"
	format := w.cfg.format
	f.nameSize = int64(len(name)) + 1
	n := headerLen(format) + len(name) + 1
	b := make([]byte, 0, n+int(padding(format, int64(n))))
	number := func(v int64, width int, shift uint) {
		for i := (width - 1) * int(shift); i >= 0; i -= int(shift) {
			b = append(b, hex[v>>i&(1<<shift-1)])
		}
	}
	switch format {
	case FormatODC:
		b = append(b, "070707"...)
		for _, v := range []int64{f.devMajor<<8 | f.devMinor, f.ino, f.mode, f.uid, f.gid, f.nlink,
			f.rdevMajor<<8 | f.rdevMinor} {
			number(v, 6, 3)
		}
		number(f.mtime, 11, 3)
		number(f.nameSize, 6, 3)
		number(f.size, 11, 3)
	default:
		if format == FormatCRC {
			b = append(b, "070702"...)
		} else {
			b = append(b, "070701"...)
		}
		for _, v := range []int64{f.ino, f.mode, f.uid, f.gid, f.nlink, f.mtime, f.size,
			f.devMajor, f.devMinor, f.rdevMajor, f.rdevMinor, f.nameSize, f.check} {
			number(v, 8, 4)
		}
	}
	b = append(b, name...)
	return b[:cap(b)]
}

// fill makes the numbers of h's header, or says why there are none.
func (w *Writer) fill(h *Header, typ Type, size int64) (fields, error) {
	f := fields{ino: h.Inode, uid: h.UID, gid: h.GID, nlink: h.NLink, size: size,
		devMajor: h.FSMajor, devMinor: h.FSMinor}
	mode := h.UnixMode & 0o7777
	switch typ {
	case TypeReg:
		f.mode = modeReg
	case TypeDir:
		f.mode = modeDir
	case TypeSymlink:
		f.mode = modeSymlink
	case TypeChar:
		f.mode = modeChar
	case TypeBlock:
		f.mode = modeBlock
	case TypeFifo:
		f.mode = modeFifo
	}
	if h.UnixMode == 0 {
		switch typ {
		case TypeDir:
			mode = 0o755
		case TypeSymlink:
			mode = 0o777
		default:
			mode = 0o644
		}
	}
	f.mode |= mode
	if typ == TypeChar || typ == TypeBlock {
		f.rdevMajor, f.rdevMinor = h.DevMajor, h.DevMinor
	}
	if f.ino == 0 {
		f.ino = w.entries + 1
	}
	if f.nlink == 0 {
		f.nlink = 1
		if typ == TypeDir {
			f.nlink = 2
		}
	}
	if !h.Modified.IsZero() {
		f.mtime = h.Modified.Unix() // the floor
	}
	// The largest value of most fields, of times and sizes, and of the two
	// halves of a device number.
	most, long, major, minor := int64(1<<32-1), int64(1<<32-1), int64(1<<32-1), int64(1<<32-1)
	if w.cfg.format == FormatODC {
		most, long, major, minor = 1<<18-1, 1<<33-1, 1<<10-1, 1<<8-1
	}
	for _, c := range []struct {
		what       string
		value, max int64
	}{
		{"inode", f.ino, most}, {"user id", f.uid, most}, {"group id", f.gid, most},
		{"link count", f.nlink, most}, {"modification time", f.mtime, long}, {"size", f.size, long},
		{"device major number", f.rdevMajor, major}, {"device minor number", f.rdevMinor, minor},
		{"file system major number", f.devMajor, major}, {"file system minor number", f.devMinor, minor},
	} {
		if c.value < 0 || c.value > c.max {
			return f, headerError(h, c.what+" does not fit "+w.cfg.format.String())
		}
	}
	return f, nil
}

// create starts an entry of size content bytes. sum is the content's sum if
// the caller knows it; a crc Writer that is not told buffers the content.
func (w *Writer) create(h *Header, size int64, sum *uint32) (*entryWriter, error) {
	if w.closed {
		return nil, errWriterClosed
	}
	if err := w.finishEntry(); err != nil {
		return nil, err
	}
	if w.out.Err != nil {
		return nil, w.out.Err
	}
	typ := h.kind()
	switch typ {
	case TypeReg, TypeDir, TypeSymlink, TypeChar, TypeBlock, TypeFifo:
	case TypeLink:
		return nil, unsupported(h, "hard link entries: write every name with the same Inode and NLink")
	case TypeSocket:
		return nil, unsupported(h, "writing sockets")
	default:
		return nil, headerError(h, "unknown type")
	}
	name := stream.StoredName(h.Name, h.RawName)
	if typ == TypeDir {
		if t := strings.TrimRight(string(name), "/"); t != "" {
			name = []byte(t)
		}
	}
	switch {
	case len(name) == 0:
		return nil, headerError(h, "empty name")
	case strings.IndexByte(string(name), 0) >= 0:
		return nil, headerError(h, "a name with a NUL")
	case string(name) == trailerName:
		return nil, headerError(h, "the name that ends an archive")
	case uint64(len(name)) >= 1<<18-1 && w.cfg.format == FormatODC, uint64(len(name)) >= 1<<31:
		return nil, headerError(h, "name too long")
	}
	var target []byte
	switch typ {
	case TypeSymlink:
		target = stream.StoredName(h.Linkname, h.RawLinkname)
		size = int64(len(target))
	case TypeReg:
		if size < 0 {
			return nil, headerError(h, "negative size")
		}
	default:
		size = 0
	}
	f, err := w.fill(h, typ, size)
	if err != nil {
		return nil, err
	}
	// Only regular files are summed, as GNU cpio does.
	buffered := false
	if w.cfg.format == FormatCRC && typ == TypeReg && size > 0 {
		if sum != nil {
			f.check = int64(*sum)
		} else if size > core.Resolve(w.cfg.maxBuffered, DefaultMaxBufferedSize) {
			return nil, unsupported(h, "content of this size in a crc archive, from a source that cannot seek")
		} else {
			buffered = true
		}
	}
	e := &entryWriter{w: w, name: h.Name, left: size, pad: padding(w.cfg.format, size)}
	header := w.encode(f, string(name))
	if buffered {
		e.header = header
	} else if _, err := w.out.Write(header); err != nil {
		return nil, err
	}
	w.entries++
	w.open = e
	if typ == TypeSymlink {
		if _, err := e.Write(target); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// byteSum is the sum of a crc archive: all bytes added up, modulo 2^32.
func byteSum(sum uint32, p []byte) uint32 {
	for _, b := range p {
		sum += uint32(b)
	}
	return sum
}

type sumWriter uint32

func (s *sumWriter) Write(p []byte) (int, error) {
	*s = sumWriter(byteSum(uint32(*s), p))
	return len(p), nil
}

// entryWriter takes the content of one entry.
type entryWriter struct {
	w      *Writer
	name   string
	left   int64
	pad    int64
	header []byte // of an entry that is buffered, else nil
	buf    []byte
	closed bool
	err    error
}

// Write implements io.Writer.
func (e *entryWriter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errWriterClosed
	}
	if e.w.out.Err != nil {
		return 0, e.w.out.Err
	}
	var tooLong error
	if int64(len(p)) > e.left {
		p, tooLong = p[:e.left], ErrWriteTooLong
	}
	if len(p) > 0 {
		if e.header != nil {
			e.buf = append(e.buf, p...)
		} else if _, err := e.w.out.Write(p); err != nil {
			return 0, err
		}
		e.left -= int64(len(p))
	}
	return len(p), tooLong
}

// Close ends the entry.
func (e *entryWriter) Close() error {
	if e.closed {
		return e.err
	}
	e.closed = true
	if e.w.open == e {
		e.w.open = nil
	}
	switch {
	case e.w.out.Err != nil:
		e.err = e.w.out.Err
	case e.left > 0:
		e.err = e.w.fail(fmt.Errorf("cpio: entry %q closed %d bytes short of its size: %w",
			e.name, e.left, io.ErrUnexpectedEOF))
	default:
		if e.header != nil {
			// The sum is the last field of the header.
			const digits = "0123456789ABCDEF"
			sum := byteSum(0, e.buf)
			for i := range 8 {
				e.header[newcHeaderLen-8+i] = digits[sum>>(28-4*i)&15]
			}
			e.w.out.Write(e.header)
			e.w.out.Write(e.buf)
			e.buf = nil
		}
		e.err = e.w.out.Zeros(e.pad)
	}
	return e.err
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (w *Writer) mark(err *error) {
	if w.out.Err == nil && !w.closed {
		*err = core.Refused(*err)
	}
}
