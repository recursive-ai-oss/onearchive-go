// Package stream is what the forward-only archive packages share: a source
// that is read front to back, with random access when it offers it, the
// readers of entry content, the counted output of a writer and the decoding of
// stored names.
package stream

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// Source is the input of an archive reader. Offsets count from the position the
// input was at when Start was called.
type Source struct {
	format  string
	src     io.Reader
	seeker  io.Seeker   // nil if the input cannot seek
	ra      io.ReaderAt // nil unless content can be read in any order
	base    int64       // input position of offset 0
	size    int64       // input length from base, if seeker != nil
	pos     int64
	current int64 // content offset of the current entry; -1 if none
	started bool
	err     error // a read error of the input, which is final
}

// New returns a Source of r. format names the archive format in errors.
func New(r io.Reader, format string) Source {
	return Source{src: r, format: format, current: -1}
}

// Start finds out what the input can do. It may be called again.
func (s *Source) Start() error {
	if s.started {
		return nil
	}
	s.started = true
	seeker, ok := s.src.(io.Seeker)
	if !ok {
		return nil
	}
	cur, err := seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil // a pipe
	}
	end, err := seeker.Seek(0, io.SeekEnd)
	if err != nil {
		return nil
	}
	if _, err := seeker.Seek(cur, io.SeekStart); err != nil {
		return err
	}
	// Devices report a length of zero, which says nothing about their content.
	if end <= cur {
		return nil
	}
	s.seeker, s.base, s.size = seeker, cur, end-cur
	s.ra, _ = s.src.(io.ReaderAt)
	return nil
}

// Pos returns the offset of the next byte of the input.
func (s *Source) Pos() int64 { return s.pos }

// At returns random access to the input, offset 0 being where it started, and
// its length; nil if the input has none.
func (s *Source) At() (io.ReaderAt, int64) {
	if s.ra == nil {
		return nil, 0
	}
	return io.NewSectionReader(s.ra, s.base, s.size), s.size
}

// SetCurrent records where the content of the entry just returned starts; a
// negative offset records that there is none. The input must be at it.
func (s *Source) SetCurrent(off int64) { s.current = off }

// Invalid returns a FormatError for data at off.
func (s *Source) Invalid(off int64, entry, expected string) error {
	return &core.FormatError{Format: s.format, Entry: entry, Offset: off, Expected: expected}
}

// Truncated returns a FormatError for input that ends at off.
func (s *Source) Truncated(off int64, entry, expected string) error {
	return &core.FormatError{Format: s.format, Entry: entry, Offset: off, Expected: expected, Err: io.ErrUnexpectedEOF}
}

// Fill reads until p is full or the input ends, and returns how much it read.
// The end of the input is not an error.
func (s *Source) Fill(p []byte) (int, error) {
	n, err := io.ReadFull(s.src, p)
	s.pos += int64(n)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	return n, err
}

// ReadFull fills p; an end of the input before that is a truncation.
func (s *Source) ReadFull(p []byte, entry, expected string) error {
	n, err := s.Fill(p)
	if err == nil && n < len(p) {
		err = s.Truncated(s.pos, entry, expected)
	}
	return err
}

// ReadData returns the next n bytes. The buffer grows as they arrive, so a
// length the input does not back costs nothing.
func (s *Source) ReadData(ctx context.Context, n int64, entry, expected string) ([]byte, error) {
	if s.seeker != nil && n > s.size-s.pos {
		return nil, s.Truncated(s.size, entry, expected)
	}
	var data []byte
	for int64(len(data)) < n {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m := int(min(n-int64(len(data)), 64<<10))
		data = slices.Grow(data, m)[:len(data)+m]
		if err := s.ReadFull(data[len(data)-m:], entry, expected); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// SkipTo passes over the input up to off, which must not lie behind it.
func (s *Source) SkipTo(ctx context.Context, off int64, entry string) error {
	n := off - s.pos
	if n <= 0 {
		return nil
	}
	if s.seeker != nil {
		if off > s.size {
			return s.Truncated(s.size, entry, "entry content")
		}
		if _, err := s.seeker.Seek(n, io.SeekCurrent); err != nil {
			return err
		}
		s.pos = off
		return nil
	}
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, err := io.CopyN(io.Discard, s.src, min(n, 1<<20))
		s.pos += m
		n -= m
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return s.Truncated(s.pos, entry, "entry content")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// SkipPadding passes over up to n bytes of padding; the input may end in them.
func (s *Source) SkipPadding(n int64) error {
	var b [4]byte
	_, err := s.Fill(b[:n])
	return err
}

// Content says where the content of an entry is.
type Content struct {
	Entry     string // its name, for errors
	Off, Size int64
	// Sum, if not nil, is the 32-bit sum of the bytes that the content must
	// have. It is checked when the content is read from start to end in order.
	Sum *uint32
}

var errClosed = core.ClosedError("onearchive: read of a closed entry")

// Open returns a reader of c. With random access each reader is independent
// and is an io.Seeker; otherwise only the current entry can be opened, once.
func (s *Source) Open(ctx context.Context, c Content) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := reader{ctx: ctx, s: s, c: c}
	if s.ra != nil {
		return &seekReader{r}, nil
	}
	if c.Size > 0 && (s.current != c.Off || s.pos != c.Off) {
		return nil, &core.UnsupportedError{Format: s.format, Entry: c.Entry,
			Feature: "reading an entry again, or after Next, from a source that cannot seek"}
	}
	return &r, nil
}

type reader struct {
	ctx         context.Context
	s           *Source
	c           Content
	pos, summed int64 // summed: the length of the prefix sum covers
	sum         uint32
	closed      uint32 // 1 after Close; read and set atomically
	err         error  // final: the content does not match its sum
}

// Read implements io.Reader.
func (r *reader) Read(p []byte) (int, error) {
	switch {
	case atomic.LoadUint32(&r.closed) != 0:
		return 0, errClosed
	case r.err != nil:
		return 0, r.err
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.pos >= r.c.Size {
		if err := r.verify(); err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	p = p[:min(int64(len(p)), r.c.Size-r.pos)]
	n, err := r.read(p)
	if r.c.Sum != nil && r.pos == r.summed {
		for _, b := range p[:n] {
			r.sum += uint32(b)
		}
		r.summed += int64(n)
	}
	r.pos += int64(n)
	if err == nil && r.pos == r.c.Size {
		err = r.verify()
	}
	return n, err
}

func (r *reader) verify() error {
	if r.c.Sum != nil && r.summed == r.c.Size && r.sum != *r.c.Sum {
		r.err = &core.ChecksumError{Format: r.s.format, Entry: r.c.Entry, Offset: r.c.Off, Checksum: "byte sum"}
	}
	return r.err
}

func (r *reader) read(p []byte) (int, error) {
	s := r.s
	at := r.c.Off + r.pos
	if s.ra != nil {
		n, err := s.ra.ReadAt(p, s.base+at)
		switch {
		case n == len(p):
			return n, nil
		case err == nil || err == io.EOF:
			return n, s.Truncated(at+int64(n), r.c.Entry, "entry content")
		}
		return n, err
	}
	// Next, or another reader of this entry, may have moved on.
	if s.current != r.c.Off || s.pos != at {
		return 0, errClosed
	}
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.src.Read(p)
	s.pos += int64(n)
	if err == io.EOF {
		err = nil
		if s.pos < r.c.Off+r.c.Size {
			err = s.Truncated(s.pos, r.c.Entry, "entry content")
		}
	}
	if err != nil {
		s.err = err
	}
	return n, err
}

// Close implements io.Closer. It does not close the input.
func (r *reader) Close() error {
	atomic.StoreUint32(&r.closed, 1)
	return nil
}

type seekReader struct{ reader }

// Seek implements io.Seeker.
func (r *seekReader) Seek(offset int64, whence int) (int64, error) {
	if atomic.LoadUint32(&r.closed) != 0 {
		return 0, errClosed
	}
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += r.pos
	case io.SeekEnd:
		offset += r.c.Size
	default:
		return 0, errors.New("onearchive: invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("onearchive: seek before the start of an entry")
	}
	r.pos = offset
	return offset, nil
}

// Append appends the whole content read from rc, which has size bytes, to dst.
// On error it returns dst as it was passed.
func Append(dst []byte, rc io.Reader, size int64) ([]byte, error) {
	out := dst
	for left := size; left > 0; {
		// Growth follows what was read: a size is not proof of content.
		n := int(min(left, max(64<<10, int64(len(out)-len(dst)))))
		out = slices.Grow(out, n)
		if _, err := io.ReadFull(rc, out[len(out):len(out)+n]); err != nil {
			return dst, err
		}
		out = out[:len(out)+n]
		left -= int64(n)
	}
	// The end is read too: it reports a checksum that does not match.
	var b [1]byte
	if _, err := rc.Read(b[:]); err != nil && err != io.EOF {
		return dst, err
	}
	return out, nil
}

// DecodeName decodes stored bytes as UTF-8, or as Latin-1 if they are not.
func DecodeName(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

// StoredName returns the bytes a writer stores for name: raw, when name is what
// raw decodes to, so that an entry read and written again keeps its bytes;
// otherwise those of name.
func StoredName(name string, raw []byte) []byte {
	if len(raw) > 0 && DecodeName(raw) == name {
		return raw
	}
	return []byte(name)
}

// Output is the output of an archive writer. Its first error is final.
type Output struct {
	W       io.Writer
	Written int64
	Err     error
}

// Write writes all of p.
func (o *Output) Write(p []byte) (int, error) {
	if o.Err != nil {
		return 0, o.Err
	}
	n, err := o.W.Write(p)
	o.Written += int64(n)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	o.Err = err
	return n, err
}

var zeros [8 << 10]byte

// Zeros writes n zero bytes.
func (o *Output) Zeros(n int64) error {
	for n > 0 && o.Err == nil {
		m := min(n, int64(len(zeros)))
		o.Write(zeros[:m])
		n -= m
	}
	return o.Err
}

// Copy writes exactly size bytes of r to w, stopping with ctx's error when ctx
// is done.
func Copy(ctx context.Context, w io.Writer, r io.Reader, size int64) error {
	buf := make([]byte, max(min(size, 64<<10), 1))
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(buf[:min(int64(len(buf)), size)])
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
			size -= int64(n)
		}
		switch {
		case err == io.EOF && size > 0:
			return io.ErrUnexpectedEOF
		case err != nil && err != io.EOF:
			return err
		}
	}
	return nil
}
