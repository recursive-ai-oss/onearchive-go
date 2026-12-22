package ar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"recursiveai.org/go/onearchive/internal/stream"
)

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	format  Format
	symbols []byte // nil without a symbol table
	spool   io.ReadWriteSeeker
}

// WithFormat sets the convention: FormatGNU (the default), FormatBSD or
// FormatCommon. Any other value is reported by the first call that writes.
func WithFormat(f Format) WriterOption {
	return func(c *writerConfig) { c.format = f }
}

// WithSymbolTable writes table, which the caller has built in the GNU layout,
// as the "/" member in front of all others. Only FormatGNU has one; with any
// other the first call that writes reports ErrHeader. The table is copied.
func WithSymbolTable(table []byte) WriterOption {
	table = append([]byte{}, table...)
	return func(c *writerConfig) { c.symbols = table }
}

// WithSpool makes a GNU Writer hold its members in f instead of in memory,
// from f's current position on: a temporary file, for an archive too large for
// memory. Close reads them back. The caller owns f, which the Writer neither
// closes nor truncates. The other forms hold nothing and leave f alone.
func WithSpool(f io.ReadWriteSeeker) WriterOption {
	return func(c *writerConfig) { c.spool = f }
}

// Writer writes an archive, in the order of the calls, to output that need not
// seek. It is not safe for concurrent use. The same calls and options give the
// same bytes.
//
// FormatBSD and FormatCommon write each member as it comes. FormatGNU puts the
// table of long names in front of the members, so it holds them, in memory or
// in the WithSpool file, and writes the archive when closed.
//
// One member is written at a time: starting another, or closing the Writer,
// closes the one still open and reports its error. A Header passed to a method
// is neither changed nor retained.
type Writer struct {
	cfg    writerConfig
	out    stream.Output
	body   *stream.Output // where members go: &out, or what holds them
	open   *entryWriter
	closed bool

	held  chunks
	spool int64  // position of the first member in the spool
	names []byte // the "//" table
}

// NewWriter returns a Writer on w. Close must be called to end the archive.
// Nothing is written before the first member or Close.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	aw := &Writer{out: stream.Output{W: w}}
	for _, o := range opts {
		o(&aw.cfg)
	}
	if aw.cfg.format == FormatUnknown {
		aw.cfg.format = FormatGNU
	}
	switch {
	case aw.cfg.format > FormatCommon:
		aw.out.Err = fmt.Errorf("%w: there is no format %d", ErrHeader, aw.cfg.format)
	case aw.cfg.format != FormatGNU && aw.cfg.symbols != nil:
		aw.out.Err = fmt.Errorf("%w: only the GNU form has a symbol table", ErrHeader)
	case len(aw.cfg.symbols) > maxSize:
		aw.out.Err = fmt.Errorf("%w: the symbol table is too large", ErrHeader)
	}
	return aw
}

var errWriterClosed = errors.New("ar: write to a closed writer or entry")

// Create starts a member whose content is then written to the result. It takes
// exactly h.Size bytes, which go behind a header that states them; closing the
// result earlier is an error that leaves the archive unusable.
//
// A Header that cannot be written leaves the Writer usable: a Type other than a
// regular file is an UnsupportedError; an empty name, a name with a NUL or a
// line feed, a name the form cannot hold (FormatCommon: more than 15 bytes, a
// '/', or a leading "#1/") and a value too large for its field are ErrHeader.
// A name "__.SYMDEF" and the like makes the member a symbol table.
func (w *Writer) Create(h *Header) (io.WriteCloser, error) {
	return w.create(h, h.Size)
}

// Add writes a whole member. Its size is len(data); h.Size is ignored.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A Writer
// cancelled inside a member cannot be used further.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e, err := w.create(h, int64(len(data)))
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

// AddFrom writes a whole member whose h.Size bytes of content are read from r;
// more that r holds is left unread.
func (w *Writer) AddFrom(h *Header, r io.Reader) error {
	return w.AddFromContext(context.Background(), h, r)
}

// AddFromContext is AddFrom, stopping with ctx's error when ctx is done. A
// Writer cancelled inside a member cannot be used further.
func (w *Writer) AddFromContext(ctx context.Context, h *Header, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e, err := w.create(h, h.Size)
	if err != nil {
		return err
	}
	if err := stream.Copy(ctx, e, r, h.Size); err != nil {
		return w.fail(err)
	}
	return e.Close()
}

// fail ends the Writer's use after a member could not be completed.
func (w *Writer) fail(err error) error {
	if w.out.Err == nil {
		w.out.Err = err
	}
	w.open = nil
	return err
}

// Close writes what is still to be written. It does not close the underlying
// writer. Further calls return the same result.
func (w *Writer) Close() error {
	return w.CloseContext(context.Background())
}

// CloseContext is Close, stopping with ctx's error when ctx is done.
func (w *Writer) CloseContext(ctx context.Context) error {
	if w.closed {
		return w.out.Err
	}
	if w.open != nil {
		if err := w.open.Close(); err != nil {
			return err
		}
	}
	if w.out.Err != nil {
		return w.out.Err
	}
	if err := ctx.Err(); err != nil {
		return w.fail(err)
	}
	if err := w.start(); err != nil {
		return w.fail(err)
	}
	if w.cfg.format == FormatGNU {
		if err := w.assemble(ctx); err != nil {
			return w.fail(err)
		}
	}
	w.closed = true
	w.held, w.names = nil, nil
	return nil
}

// start writes the magic, or for the GNU form finds where members are held,
// before the first of them.
func (w *Writer) start() error {
	if w.body != nil {
		return nil
	}
	switch {
	case w.cfg.format != FormatGNU:
		w.body = &w.out
		_, err := w.out.Write([]byte(magic))
		return err
	case w.cfg.spool != nil:
		at, err := w.cfg.spool.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		w.spool, w.body = at, &stream.Output{W: w.cfg.spool}
	default:
		w.body = &stream.Output{W: &w.held}
	}
	return nil
}

// assemble writes a GNU archive: the magic, the tables, the members.
func (w *Writer) assemble(ctx context.Context) error {
	w.out.Write([]byte(magic))
	if t := w.cfg.symbols; t != nil {
		w.out.Write(header("/", "0", "0", "0", "0", int64(len(t))))
		w.out.Write(t)
		w.out.Write(pad(len(t)))
	}
	if len(w.names) > 0 {
		// GNU ar leaves the other fields of this header blank.
		if len(w.names) > maxSize {
			return fmt.Errorf("%w: the long-name table is too large", ErrHeader)
		}
		w.out.Write(header("//", "", "", "", "", int64(len(w.names))))
		w.out.Write(w.names)
		w.out.Write(pad(len(w.names)))
	}
	if w.out.Err != nil {
		return w.out.Err
	}
	if w.cfg.spool != nil {
		if _, err := w.cfg.spool.Seek(w.spool, io.SeekStart); err != nil {
			return err
		}
		return stream.Copy(ctx, &w.out, w.cfg.spool, w.body.Written)
	}
	for _, c := range w.held {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := w.out.Write(c); err != nil {
			return err
		}
	}
	return nil
}

// header returns a member header. Every text fits its field.
func header(name, mtime, uid, gid, mode string, size int64) []byte {
	b := bytes.Repeat([]byte{' '}, headerLen)
	copy(b[0:], name)
	copy(b[16:], mtime)
	copy(b[28:], uid)
	copy(b[34:], gid)
	copy(b[40:], mode)
	copy(b[48:], strconv.FormatInt(size, 10))
	copy(b[58:], "`\n")
	return b
}

// pad returns what follows a member of n bytes.
func pad(n int) []byte {
	if n&1 == 0 {
		return nil
	}
	return []byte{'\n'}
}

func headerError(h *Header, reason string) error {
	return fmt.Errorf("%w: entry %s: %s", ErrHeader, strconv.Quote(h.Name), reason)
}

// nameField returns what goes in the header's name field, the name that goes in
// front of the content (BSD) and the name to add to the table (GNU).
func (w *Writer) nameField(h *Header, name string) (field, inline, table string, err error) {
	switch {
	case name == "":
		return "", "", "", headerError(h, "empty name")
	case strings.ContainsAny(name, "\x00\n"):
		return "", "", "", headerError(h, "a name with a NUL or a line feed")
	case len(name) > 1<<20:
		return "", "", "", headerError(h, "name too long")
	}
	// A leading '/' or "#1/" would be read as a reference.
	reference := name[0] == '/' || strings.HasPrefix(name, bsdPrefix)
	switch w.cfg.format {
	case FormatBSD:
		// A bare name loses its trailing spaces and one '/' when read.
		if len(name) <= nameLen && !reference && !strings.Contains(name, " ") && !strings.HasSuffix(name, "/") {
			return name, "", "", nil
		}
		return bsdPrefix + strconv.Itoa(len(name)), name, "", nil
	case FormatCommon:
		// Some tools end an inline name at its first '/'.
		if len(name) >= nameLen || strings.HasPrefix(name, bsdPrefix) || strings.Contains(name, "/") {
			return "", "", "", headerError(h, "the name needs the GNU or BSD form")
		}
		return name + "/", "", "", nil
	}
	if len(name) < nameLen && !reference && !strings.Contains(name, "/") {
		return name + "/", "", "", nil
	}
	return "/" + strconv.Itoa(len(w.names)), "", name + "/\n", nil
}

// create starts a member of size content bytes. Everything is checked before
// anything is written, so that a refused header leaves the archive as it was.
func (w *Writer) create(h *Header, size int64) (*entryWriter, error) {
	if w.closed {
		return nil, errWriterClosed
	}
	if w.open != nil {
		if err := w.open.Close(); err != nil {
			return nil, err
		}
	}
	if w.out.Err != nil {
		return nil, w.out.Err
	}
	if h.Type != 0 {
		return nil, &UnsupportedError{Format: formatName, Entry: h.Name, Feature: "anything but regular files"}
	}
	field, inline, table, err := w.nameField(h, string(stream.StoredName(h.Name, h.RawName)))
	if err != nil {
		return nil, err
	}
	var mtime int64
	if !h.Modified.IsZero() {
		mtime = h.Modified.Unix() // the floor
	}
	switch {
	case size < 0 || size > maxSize-int64(len(inline)):
		return nil, headerError(h, "size does not fit")
	case h.UID < 0 || h.UID > maxID || h.GID < 0 || h.GID > maxID:
		return nil, headerError(h, "user or group id does not fit")
	case mtime < 0 || mtime > maxTime:
		return nil, headerError(h, "modification time does not fit")
	case len(field) > nameLen || len(w.names)+len(table) > maxSize:
		return nil, headerError(h, "too many long names")
	}
	mode := h.UnixMode & 0o7777
	if h.UnixMode == 0 {
		mode = 0o644
	}
	if err := w.start(); err != nil {
		return nil, w.fail(err)
	}
	stored := size + int64(len(inline))
	b := header(field, strconv.FormatInt(mtime, 10), strconv.FormatInt(h.UID, 10), strconv.FormatInt(h.GID, 10),
		strconv.FormatInt(0o100000|mode, 8), stored)
	if _, err := w.body.Write(append(b, inline...)); err != nil {
		return nil, w.fail(err)
	}
	w.names = append(w.names, table...)
	w.open = &entryWriter{w: w, name: h.Name, left: size, odd: stored&1 != 0}
	return w.open, nil
}

// entryWriter takes the content of one member.
type entryWriter struct {
	w      *Writer
	name   string
	left   int64
	odd    bool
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
		if _, err := e.w.body.Write(p); err != nil {
			return 0, e.w.fail(err)
		}
		e.left -= int64(len(p))
	}
	return len(p), tooLong
}

// Close pads the member to an even length.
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
		e.err = e.w.fail(fmt.Errorf("ar: entry %q closed %d bytes short of its size: %w",
			e.name, e.left, io.ErrUnexpectedEOF))
	case e.odd:
		if _, err := e.w.body.Write([]byte{'\n'}); err != nil {
			e.err = e.w.fail(err)
		}
	}
	return e.err
}

// chunks holds bytes without moving them as they grow.
type chunks [][]byte

// Write implements io.Writer.
func (c *chunks) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		last := len(*c) - 1
		if last < 0 || len((*c)[last]) == cap((*c)[last]) {
			size := 4 << 10
			if last >= 0 {
				size = min(2*cap((*c)[last]), 1<<20)
			}
			*c = append(*c, make([]byte, 0, size))
			last++
		}
		m := min(len(p), cap((*c)[last])-len((*c)[last]))
		(*c)[last] = append((*c)[last], p[:m]...)
		p = p[m:]
	}
	return n, nil
}
