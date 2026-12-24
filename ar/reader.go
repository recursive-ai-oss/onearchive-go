package ar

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

const defaultMaxNameTable = 8 << 20

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits   Limits
	special  bool
	maxTable int64
}

// WithLimits sets the limits. The default is the zero Limits. Names and sizes
// are checked when a member's header is read, before the member is returned.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithSpecialMembers lists symbol tables and the long-name table as entries,
// told apart by their Kind. By default they are left out.
func WithSpecialMembers() ReaderOption {
	return func(c *readerConfig) { c.special = true }
}

// WithMaxNameTableSize bounds the "//" table of long names, which is held in
// memory. Zero means the default of 8 MiB, a negative value no limit.
func WithMaxNameTableSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxTable = n }
}

// Entry is a member of an archive being read.
type Entry struct {
	Header
	// Kind tells files from tables; other than MemberRegular only with
	// WithSpecialMembers.
	Kind MemberKind
	// Style is how the name is stored, and Field the header's name field
	// without its padding.
	Style NameStyle
	Field string
	// StoredMode is the stored mode, which may carry file type bits.
	StoredMode int64
	// Offset is where the member's header starts and DataOffset where its
	// content starts, after a BSD name.
	Offset, DataOffset int64

	reader *Reader
	table  []byte // the content of the long-name table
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

	started        bool
	dataEnd, pad   int64 // of the current member
	table          []byte
	hasTable       bool
	names          map[string]string // decoded names of the table, by field
	nameBytes      int               // held by names
	entries, total int64
	err            error

	header [headerLen]byte
}

// NewReader returns a Reader of the archive that starts at r's current
// position. Nothing is read until the first call to Next.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	ar := &Reader{src: stream.New(r, formatName)}
	for _, o := range opts {
		o(&ar.cfg)
	}
	return ar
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

// Next returns the next member, or io.EOF after the last one. What is left of
// the previous member's content is passed over. An error other than io.EOF is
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
	for {
		e, err := r.next(ctx)
		if err != nil {
			r.err = err
			r.src.SetCurrent(-1)
			return nil, err
		}
		if e != nil {
			return e, nil
		}
	}
}

// Entries iterates over the members in archive order, duplicates included, as
// Next does: it does not rewind, and continues after the last member returned.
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

func (r *Reader) start() error {
	if err := r.src.Start(); err != nil {
		return err
	}
	var b [len(magic)]byte
	if err := r.src.ReadFull(b[:], "", "the ar magic"); err != nil {
		return err
	}
	switch string(b[:]) {
	case magic:
	case thinMagic:
		return &UnsupportedError{Format: formatName, Feature: "thin archives"}
	default:
		return r.src.Invalid(0, "", "the ar magic")
	}
	r.started, r.dataEnd = true, int64(len(magic))
	return nil
}

// number parses a field of digits padded with spaces; a blank field is zero.
func number(field []byte, base int64) (v int64, blank, ok bool) {
	field = bytes.TrimRight(field, " ")
	// No field has more than 12 digits, so v cannot overflow.
	for _, c := range field {
		d := int64(c) - '0'
		if d < 0 || d >= base {
			return 0, false, false
		}
		v = v*base + d
	}
	return v, len(field) == 0, true
}

// next reads one member; it returns nil, nil for one that is not listed.
func (r *Reader) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.started {
		if err := r.start(); err != nil {
			return nil, err
		}
	}
	r.src.SetCurrent(-1)
	if err := r.src.SkipTo(ctx, r.dataEnd, ""); err != nil {
		return nil, err
	}
	// A last member of odd length may lack its padding.
	if err := r.src.SkipPadding(r.pad); err != nil {
		return nil, err
	}
	r.pad = 0

	off := r.src.Pos()
	b := r.header[:]
	n, err := r.src.Fill(b)
	switch {
	case err != nil:
		return nil, err
	case n == 0:
		return nil, io.EOF
	case n < headerLen:
		return nil, r.src.Truncated(r.src.Pos(), "", "a member header")
	case string(b[58:60]) != "`\n":
		return nil, r.src.Invalid(off, "", "the end of a member header")
	}
	mtime, _, ok1 := number(b[16:28], 10)
	uid, _, ok2 := number(b[28:34], 10)
	gid, _, ok3 := number(b[34:40], 10)
	mode, _, ok4 := number(b[40:48], 8)
	size, blank, ok5 := number(b[48:58], 10)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || blank {
		return nil, r.src.Invalid(off, "", "numbers in the member header")
	}
	if err := core.CheckEntries(r.cfg.limits, formatName, uint64(r.entries)+1); err != nil {
		return nil, err
	}
	r.entries++
	r.dataEnd, r.pad = off+headerLen+size, size&1

	field := bytes.TrimRight(b[:nameLen], " ")
	e := &Entry{Field: string(field), StoredMode: mode, Offset: off, DataOffset: off + headerLen, reader: r}
	e.Size = size

	var name []byte
	switch {
	case string(field) == "//":
		return r.nameTable(ctx, e, mtime, uid, gid)
	case string(field) == "/" || string(field) == "/SYM64/":
		e.Kind, name = MemberSymbolTable, field
	case len(field) > 0 && field[0] == '/':
		e.Style = NameGNUTable
		if name, err = r.tableName(off, field[1:]); err != nil {
			return nil, err
		}
	case bytes.HasPrefix(field, []byte(bsdPrefix)) && field[len(field)-1] != '/':
		e.Style = NameBSD
		length, blank, ok := number(field[len(bsdPrefix):], 10)
		if !ok || blank || length > size {
			return nil, r.src.Invalid(off, "", "the length of a name within the member")
		}
		if err := r.checkLength(length); err != nil {
			return nil, err
		}
		stored, err := r.src.ReadData(ctx, length, "", "a member name")
		if err != nil {
			return nil, err
		}
		name = bytes.TrimRight(stored, "\x00")
		e.DataOffset += length
		e.Size -= length
	default:
		name = bytes.TrimSuffix(field, []byte("/"))
	}
	if len(name) == 0 {
		return nil, r.src.Invalid(off, "", "a member name")
	}
	if isSymbolTableName(name) {
		e.Kind = MemberSymbolTable
	}
	if e.Kind != MemberRegular && !r.cfg.special {
		return nil, nil
	}
	if err := r.checkLength(int64(len(name))); err != nil {
		return nil, err
	}
	e.RawName = bytes.Clone(name)
	if e.Style == NameGNUTable {
		e.Name = r.sharedName(e.Field, name)
	} else {
		e.Name = stream.DecodeName(name)
	}
	return r.admit(e, mtime, uid, gid)
}

// admit fills in a listed member and checks it against the limits.
func (r *Reader) admit(e *Entry, mtime, uid, gid int64) (*Entry, error) {
	if err := core.CheckName(r.cfg.limits, formatName, e.Name); err != nil {
		return nil, err
	}
	if err := core.AddSize(r.cfg.limits, formatName, e.Name, uint64(e.Size), &r.total); err != nil {
		return nil, err
	}
	e.Modified = time.Unix(mtime, 0).UTC()
	e.UID, e.GID = uid, gid
	if e.UnixMode = e.StoredMode & 0o7777; e.UnixMode == 0 {
		e.UnixMode = NoPermissions
	}
	if e.table == nil {
		r.src.SetCurrent(e.DataOffset)
	}
	return e, nil
}

// checkLength checks the length of a name before it is read.
func (r *Reader) checkLength(n int64) error {
	// No limit lets through more than a slice holds.
	if n > math.MaxInt32 {
		return &LimitError{Format: formatName, Limit: "MaxNameLength", Max: math.MaxInt32, Value: n}
	}
	return core.CheckNameLength(r.cfg.limits, formatName, int(n))
}

// nameTable reads the "//" member, which names the members after it.
func (r *Reader) nameTable(ctx context.Context, e *Entry, mtime, uid, gid int64) (*Entry, error) {
	if maximum := core.Resolve(r.cfg.maxTable, defaultMaxNameTable); e.Size > maximum {
		return nil, &LimitError{Format: formatName, Limit: "MaxNameTableSize", Max: maximum, Value: e.Size}
	}
	table, err := r.src.ReadData(ctx, e.Size, "//", "the long-name table")
	if err != nil {
		return nil, err
	}
	r.table, r.hasTable = table, true
	r.names, r.nameBytes = map[string]string{}, 0
	if !r.cfg.special {
		return nil, nil
	}
	e.Kind, e.Name, e.RawName = MemberLongNameTable, "//", []byte("//")
	e.table = table
	if e.table == nil {
		e.table = []byte{}
	}
	return r.admit(e, mtime, uid, gid)
}

// sharedName decodes a name of the long-name table, giving the members that
// refer to it in the same way one string. Any number of members may name one
// long line. What is kept is bounded by the table's size, twice over for the
// decoding from Latin-1: references into the middle of lines could otherwise
// keep far more.
func (r *Reader) sharedName(field string, stored []byte) string {
	if name, ok := r.names[field]; ok {
		return name
	}
	name := stream.DecodeName(stored)
	if r.nameBytes+len(name) <= 2*len(r.table) {
		r.names[field] = name
		r.nameBytes += len(name)
	}
	return name
}

// tableName returns the name that "/offset" refers to: the bytes of the table
// from there to the end of the line, less a closing '/'.
func (r *Reader) tableName(off int64, ref []byte) ([]byte, error) {
	at, blank, ok := number(ref, 10)
	if !ok || blank || !r.hasTable || at >= int64(len(r.table)) {
		return nil, r.src.Invalid(off, "", "a reference into the long-name table")
	}
	// The line is measured before it is looked at, so that a table without
	// line ends costs each reference no more than the limit on names.
	line := r.table[at:]
	longest := core.Resolve(int64(r.cfg.limits.MaxNameLength), core.DefaultMaxNameLength)
	if longest < int64(len(line))-2 {
		line = line[:longest+2] // the '/', the '\n'
	}
	end := bytes.IndexByte(line, '\n')
	if end < 0 {
		if len(line) < len(r.table)-int(at) {
			return nil, r.checkLength(int64(len(line)))
		}
		return nil, r.src.Invalid(off, "", "a line end in the long-name table")
	}
	return bytes.TrimSuffix(line[:end], []byte("/")), nil
}

// Open returns the member's content.
//
// When the archive's source is an io.ReaderAt and an io.Seeker, any member can
// be opened at any time, each call gives an independent reader that is also an
// io.Seeker, and readers may be used concurrently. Otherwise only the member
// last returned by Next can be opened, its content can be read once, and the
// next call to Next ends it; other calls fail with ErrUnsupported. The
// long-name table can always be opened.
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
	if e.table != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return core.ReadCloser(bytes.NewReader(e.table)), nil
	}
	return e.reader.src.Open(ctx, e.content())
}

func (e *Entry) content() stream.Content {
	return stream.Content{Entry: e.Name, Off: e.DataOffset, Size: e.Size}
}

// Append appends the member's whole content to dst and returns the extended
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
	return stream.Append(dst, rc, e.Size)
}

// Probe reports whether the archive held in the first size bytes of r starts
// with the magic of an ar archive, thin ones included. Unreadable input is
// reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	var b [len(magic)]byte
	if size < int64(len(b)) {
		return false
	}
	n, _ := r.ReadAt(b[:], 0)
	return n == len(b) && (string(b[:]) == magic || string(b[:]) == thinMagic)
}
