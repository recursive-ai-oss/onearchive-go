package cfb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

// DefaultMaxBufferedSize is the bound WithMaxBufferedSize replaces.
const DefaultMaxBufferedSize = 1 << 30

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	version     int
	lenient     bool
	maxBuffered int64
	maxEntries  int
}

// WithVersion sets the format version: 3, with 512-byte sectors, or 4, with
// 4096-byte sectors. The default is 3, which more programs read; a version 3
// file cannot reach 2 GiB.
func WithVersion(v int) WriterOption {
	return func(c *writerConfig) { c.version = v }
}

// WithLenientNames lets names hold '/', '\', ':' and '!', which [MS-CFB] 2.6.1
// forbids and some files nevertheless use.
func WithLenientNames() WriterOption {
	return func(c *writerConfig) { c.lenient = true }
}

// WithMaxBufferedSize bounds the stream content the Writer holds in memory,
// which is what Add and AddReader take, and AddFunc streams under 4096 bytes.
// Zero means DefaultMaxBufferedSize, a negative value no limit. AddReaderAt,
// CopyFrom and larger AddFunc streams hold no content.
func WithMaxBufferedSize(n int64) WriterOption {
	return func(c *writerConfig) { c.maxBuffered = n }
}

// WithWriterMaxDirectoryEntries bounds the entries of the file, the root included. Zero
// means DefaultMaxDirectoryEntries, so that a Reader opens the file without
// raising that bound; a negative value leaves only the format's own.
func WithWriterMaxDirectoryEntries(n int) WriterOption {
	return func(c *writerConfig) { c.maxEntries = n }
}

// Writer makes a compound file. Entries are gathered in any order through Root
// and the file is written by Close: its layout depends on every name and size,
// and the output is an io.Writer that cannot go back.
//
// The output depends only on the entries and the options, not on the order they
// were added in; the clock is never read. The one exception is AddFunc: streams
// of 4096 bytes or more added with it are laid out in the order of those calls,
// which is the order they are produced in.
//
// A refused call changes nothing, and the Writer stays usable. A Writer is not
// safe for concurrent use.
type Writer struct {
	out      io.Writer
	version  int
	lenient  bool
	root     StorageWriter
	count    int64 // directory entries, the root included
	maxCount int64
	buffered int64
	maxBuf   int64
	lock     uint32   // the range lock sector
	funcs    []*wnode // the AddFunc streams, in the order added
	err      error    // a bad option, or why the file could not be written
	closed   bool
}

// NewWriter returns a Writer of a compound file to w. An option out of range is
// reported by the first call that adds something, and by Close.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	var c writerConfig
	c.version = 3
	for _, o := range opts {
		o(&c)
	}
	wr := &Writer{
		out: w, version: c.version, lenient: c.lenient, count: 1,
		maxCount: min(core.Resolve(int64(c.maxEntries), DefaultMaxDirectoryEntries), maxRegularSector+1),
		maxBuf:   core.Resolve(c.maxBuffered, DefaultMaxBufferedSize),
		// The sector that covers offset 0x7FFFFF00 ([MS-CFB] 2.8).
		lock: 0x7FFFFF00/4096 - 1,
	}
	wr.root = StorageWriter{w: wr, node: &wnode{storage: true}}
	if c.version != 3 && c.version != 4 {
		wr.err = &fs.PathError{Op: "create", Path: "version", Err: fs.ErrInvalid}
	}
	return wr
}

// Root returns the root storage of the new file.
func (w *Writer) Root() *StorageWriter { return &w.root }

// wnode is a storage or stream to be written.
type wnode struct {
	name    []uint16
	storage bool
	// made records that CreateStorage, SetMetadata or CopyFrom asked for the
	// storage, so that it is not just a parent of something.
	made              bool
	clsid             CLSID
	state             uint32
	created, modified uint64
	kids              map[string]*wnode // by nameKey

	// A stream's content: data, or size bytes of at, or a stream of a Reader,
	// or what fn writes.
	fn    func(io.Writer) error
	rec   int // the directory record of an fn stream, set while writing
	data  []byte
	at    io.ReaderAt
	entry *Entry
	size  int64
}

// nameKey is equal for names [MS-CFB] 2.6.4 holds to be the same.
func nameKey(name []uint16) string {
	b := make([]byte, 0, 2*len(name))
	for _, u := range name {
		u = upper(u)
		b = append(b, byte(u>>8), byte(u))
	}
	return string(b)
}

func (n *wnode) add(c *wnode) {
	if n.kids == nil {
		n.kids = make(map[string]*wnode)
	}
	n.kids[nameKey(c.name)] = c
}

// StorageWriter is a storage of a file being written. It comes from a Writer;
// the zero value is not usable.
type StorageWriter struct {
	w *Writer
	// node is nil while the storage, named by At, holds nothing yet.
	node   *wnode
	parent *StorageWriter
	name   []uint16
}

func pathError(op, name string, err error) error {
	return &fs.PathError{Op: op, Path: name, Err: err}
}

func (s *StorageWriter) usable() error {
	if s.w.closed {
		return pathError("create", "", fs.ErrClosed)
	}
	return s.w.err
}

// checkName turns a name into its stored form.
func (w *Writer) checkName(name string) ([]uint16, error) {
	u, ok := nameUnits(name)
	// 32 units with the terminating null ([MS-CFB] 2.6.1).
	ok = ok && len(u) >= 1 && len(u) <= 31 && !slices.Contains(u, 0)
	if ok && !w.lenient {
		ok = !slices.ContainsFunc(u, func(c uint16) bool {
			return c == '/' || c == '\\' || c == ':' || c == '!'
		})
	}
	if !ok {
		return nil, pathError("create", name, fs.ErrInvalid)
	}
	return u, nil
}

// resolve finds the storage's node if it is in the file, and otherwise counts
// the storages that have to be made to put it there.
func (s *StorageWriter) resolve() (missing int64, err error) {
	if s.node != nil {
		return 0, nil
	}
	// At makes chains as long as the caller's path, so no recursion.
	var chain []*StorageWriter
	for p := s; p.node == nil; p = p.parent {
		chain = append(chain, p)
	}
	for _, p := range slices.Backward(chain) {
		if p.parent.node == nil {
			missing++
			continue
		}
		c := p.parent.node.kids[nameKey(p.name)]
		switch {
		case c == nil:
			missing++
		case !c.storage:
			return 0, pathError("create", NameFromUTF16(p.name), fs.ErrExist)
		default:
			p.node = c
		}
	}
	return missing, nil
}

// attach puts the storage and the parents it lacks in the file. resolve must
// have succeeded.
func (s *StorageWriter) attach() *wnode {
	var chain []*StorageWriter
	for p := s; p.node == nil; p = p.parent {
		chain = append(chain, p)
	}
	for _, p := range slices.Backward(chain) {
		p.node = &wnode{name: p.name, storage: true}
		p.parent.node.add(p.node)
		s.w.count++
	}
	return s.node
}

// room checks that n more directory entries fit.
func (w *Writer) room(n int64) error {
	if n > w.maxCount-w.count {
		return &LimitError{Format: format, Limit: "MaxDirectoryEntries", Max: w.maxCount, Value: w.count + n}
	}
	return nil
}

// At returns the storage at the given names below s, one name a level; with no
// name it is s. Storages that are not there yet are put in the file when
// something is first stored in them, so a call that is then refused leaves no
// trace. It fails for a name that cannot be stored or that is a stream's.
func (s *StorageWriter) At(names ...string) (_ *StorageWriter, err error) {
	defer s.mark(&err)
	if err := s.usable(); err != nil {
		return nil, err
	}
	for _, name := range names {
		u, err := s.w.checkName(name)
		if err != nil {
			return nil, err
		}
		s = &StorageWriter{w: s.w, parent: s, name: u}
		if _, err := s.resolve(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// check validates metadata given for s and returns its FILETIMEs.
func (s *StorageWriter) check(m Metadata) (created, modified uint64, err error) {
	created, ok1 := fileTime(m.Created, m.CreatedFileTime)
	modified, ok2 := fileTime(m.Modified, m.ModifiedFileTime)
	// The root records no creation time ([MS-CFB] 2.6.2).
	if !ok1 || !ok2 || s == &s.w.root && created != 0 {
		return 0, 0, pathError("set metadata", "", fs.ErrInvalid)
	}
	return created, modified, nil
}

// SetMetadata replaces what the storage records, putting the storage in the
// file if it is not there. The root cannot record a creation time, and giving
// it one is refused.
func (s *StorageWriter) SetMetadata(m Metadata) (err error) {
	defer s.mark(&err)
	if err := s.usable(); err != nil {
		return err
	}
	created, modified, err := s.check(m)
	if err != nil {
		return err
	}
	missing, err := s.resolve()
	if err == nil {
		err = s.w.room(missing)
	}
	if err != nil {
		return err
	}
	n := s.attach()
	n.made = true
	n.clsid, n.state, n.created, n.modified = m.CLSID, m.StateBits, created, modified
	return nil
}

// prepare checks that an entry of the given name can be added to s, and returns
// its stored name and the number of parents still to be made.
func (s *StorageWriter) prepare(name string) ([]uint16, int64, error) {
	if err := s.usable(); err != nil {
		return nil, 0, err
	}
	u, err := s.w.checkName(name)
	if err != nil {
		return nil, 0, err
	}
	missing, err := s.resolve()
	if err != nil {
		return nil, 0, err
	}
	return u, missing, s.w.room(missing + 1)
}

// CreateStorage adds a storage to s. A name already in s is refused with an
// error matching fs.ErrExist, except that of a storage which is there only as a
// parent, which takes the metadata. Names are the same if they differ only in
// case ([MS-CFB] 2.6.4).
func (s *StorageWriter) CreateStorage(name string, m Metadata) (_ *StorageWriter, err error) {
	defer s.mark(&err)
	if err := s.usable(); err != nil {
		return nil, err
	}
	u, err := s.w.checkName(name)
	if err != nil {
		return nil, err
	}
	c := &StorageWriter{w: s.w, parent: s, name: u}
	// A storage asked for again is refused; a stream of that name fails below.
	if _, err := c.resolve(); err != nil {
		return nil, err
	}
	if c.node != nil && c.node.made {
		return nil, pathError("create", name, fs.ErrExist)
	}
	if err := c.SetMetadata(m); err != nil {
		return nil, err
	}
	return c, nil
}

// put adds a stream that prepare has passed.
func (s *StorageWriter) put(name string, u []uint16, missing int64, c *wnode) error {
	if missing == 0 && s.node.kids[nameKey(u)] != nil {
		return pathError("create", name, fs.ErrExist)
	}
	// [MS-CFB] 2.6.1: a version 3 stream is at most 2 GiB.
	if s.w.version == 3 && c.size > 1<<31 {
		return &UnsupportedError{Format: format, Entry: name, Feature: "stream over 2 GiB in a version 3 file"}
	}
	c.name = u
	s.attach().add(c)
	s.w.count++
	return nil
}

// Add adds a stream holding a copy of data. A name already in s is refused with
// an error matching fs.ErrExist. A stream records no CLSID and no times
// ([MS-CFB] 2.6.1).
func (s *StorageWriter) Add(name string, data []byte) (err error) {
	defer s.mark(&err)
	u, missing, err := s.prepare(name)
	if err != nil {
		return err
	}
	if int64(len(data)) > s.w.maxBuf-s.w.buffered {
		return s.w.overBuffered(name, int64(len(data)))
	}
	if err := s.put(name, u, missing, &wnode{data: bytes.Clone(data), size: int64(len(data))}); err != nil {
		return err
	}
	s.w.buffered += int64(len(data))
	return nil
}

func (w *Writer) overBuffered(name string, n int64) error {
	return &LimitError{Format: format, Entry: name, Limit: "MaxBufferedBytes", Max: w.maxBuf,
		Value: core.Clamp(uint64(w.buffered) + uint64(n))}
}

// AddReader is Add for content read from r to its end, at the time of the call.
// If r fails, its error is returned and nothing is added.
func (s *StorageWriter) AddReader(name string, r io.Reader) (err error) {
	defer s.mark(&err)
	u, missing, err := s.prepare(name)
	if err != nil {
		return err
	}
	// One byte more than fits tells a stream that fits from one that does not.
	room := s.w.maxBuf - s.w.buffered
	if room < 1<<62 {
		r = io.LimitReader(r, room+1)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(data)) > room {
		return s.w.overBuffered(name, int64(len(data)))
	}
	if err := s.put(name, u, missing, &wnode{data: data, size: int64(len(data))}); err != nil {
		return err
	}
	s.w.buffered += int64(len(data))
	return nil
}

// AddReaderAt adds a stream holding the first size bytes of r, which are not
// read until Close: r must stay usable and unchanged until then. Use it for
// content too large to hold.
func (s *StorageWriter) AddReaderAt(name string, r io.ReaderAt, size int64) (err error) {
	defer s.mark(&err)
	u, missing, err := s.prepare(name)
	if err != nil {
		return err
	}
	if size < 0 {
		return pathError("create", name, fs.ErrInvalid)
	}
	return s.put(name, u, missing, &wnode{at: r, size: size})
}

// AddFunc adds a stream of exactly size bytes, which write produces while Close
// writes the file. Nothing is run by AddFunc itself.
//
// Close runs the functions one at a time, on its own goroutine, each once, in
// the order of the AddFunc calls, whatever storages the streams are in and
// however large they are. A function can therefore use what an earlier one
// computed: a stream holding a digest of another is added after it. Functions
// of empty streams are run too.
//
// write must write size bytes to its argument, which is valid until write
// returns and is not safe for concurrent use. A stream of 4096 bytes or more
// goes straight to the output and is not held in memory; a smaller one is held
// until the file is nearly done, and counts towards WithMaxBufferedSize.
//
// Close fails, and what it wrote is not a compound file, if write returns an
// error (which Close's error wraps), writes more than size bytes (the Write
// that would is cut short with ErrWriteTooLong) or fewer (the error matches
// io.ErrUnexpectedEOF). Close fails so even if write ignores the error of a
// Write and returns nil. Once a function has failed, or Close has failed for
// another reason, the functions after it are not run.
//
// Under CloseContext, Write returns ctx's error once ctx is done. A function
// that works for long between writes should watch ctx itself.
//
// While Close runs, the Writer is closed: a function that adds to it gets
// fs.ErrClosed, and one that closes it gets an error matching fs.ErrClosed. A
// panic in write is not recovered; a later Close reports the file as unfinished.
func (s *StorageWriter) AddFunc(name string, size int64, write func(io.Writer) error) (err error) {
	defer s.mark(&err)
	u, missing, err := s.prepare(name)
	if err != nil {
		return err
	}
	if size < 0 || write == nil {
		return pathError("create", name, fs.ErrInvalid)
	}
	var held int64
	if size < miniCutoff {
		held = size
	}
	if held > 0 && held > s.w.maxBuf-s.w.buffered {
		return s.w.overBuffered(name, held)
	}
	c := &wnode{fn: write, size: size}
	if err := s.put(name, u, missing, c); err != nil {
		return err
	}
	s.w.funcs = append(s.w.funcs, c)
	s.w.buffered += held
	return nil
}

// funcWriter is what an AddFunc function writes to.
type funcWriter struct {
	ctx  context.Context
	out  io.Writer // nil once the function has returned
	left int64     // bytes of the stream still to come
	err  error     // the first failed Write
}

func (f *funcWriter) Write(p []byte) (int, error) {
	if f.out == nil {
		return 0, fs.ErrClosed
	}
	if f.err == nil {
		f.err = f.ctx.Err()
	}
	if f.err != nil {
		return 0, f.err
	}
	k := int(min(int64(len(p)), f.left))
	n, err := f.out.Write(p[:k])
	f.left -= int64(n)
	if err == nil && k < len(p) {
		err = ErrWriteTooLong
	}
	f.err = err
	return n, err
}

// produce runs the function of n, sending what it writes to out.
func produce(ctx context.Context, n *wnode, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f := &funcWriter{ctx: ctx, out: out, left: n.size}
	defer func() { f.out = nil }()
	err := n.fn(f)
	if err == nil {
		err = f.err
	}
	if err == nil && f.left > 0 {
		err = fmt.Errorf("cfb: %d bytes short of the size of the stream: %w", f.left, io.ErrUnexpectedEOF)
	}
	if err != nil {
		return pathError("write", NameFromUTF16(n.name), err)
	}
	return nil
}

// errUnfinished is what Close reports while it is running, and after a panic.
var errUnfinished = errors.Join(errors.New("cfb: the file was not finished"), fs.ErrClosed)

// CopyFrom copies what the storage e of a Reader holds, at every depth, into s,
// and gives s the CLSID, state bits and times of e. Either may be a root or
// not. Names, state bits, CLSIDs, times and content are kept, except where
// [MS-CFB] requires zero: the creation time of the root, and the CLSID and
// times of streams.
//
// Content is not read until Close, so e's Reader must stay open until then.
//
// Nothing is copied if anything is refused: e being a stream, a name that s
// already holds, or a name the Writer does not accept, as a file that was not
// written by the rules may have (see WithLenientNames).
func (s *StorageWriter) CopyFrom(e *Entry) (err error) {
	defer s.mark(&err)
	if err := s.usable(); err != nil {
		return err
	}
	if e.typ == TypeStream {
		return pathError("copy", e.Name, fs.ErrInvalid)
	}
	missing, err := s.resolve()
	if err != nil {
		return err
	}

	// Build the copy apart, so that a refusal leaves s as it was.
	top := &wnode{storage: true}
	type pair struct {
		from *Entry
		to   *wnode
	}
	var added int64
	for queue := []pair{{e, top}}; len(queue) > 0; queue = queue[1:] {
		p := queue[0]
		for _, c := range p.from.children {
			name := NameFromUTF16(c.raw)
			u, err := s.w.checkName(name)
			if err != nil {
				return err
			}
			key := nameKey(u)
			if p.to == top && s.node != nil && s.node.kids[key] != nil {
				return pathError("copy", name, fs.ErrExist)
			}
			n := &wnode{name: u, storage: c.typ == TypeStorage, state: c.StateBits}
			if n.storage {
				n.made = true
				n.clsid, n.created, n.modified = c.CLSID, c.CreatedFileTime, c.ModifiedFileTime
				queue = append(queue, pair{c, n})
			} else {
				n.entry, n.size = c, c.size
				if s.w.version == 3 && n.size > 1<<31 {
					return &UnsupportedError{Format: format, Entry: name, Feature: "stream over 2 GiB in a version 3 file"}
				}
			}
			p.to.add(n)
			added++
		}
	}
	if err := s.w.room(missing + added); err != nil {
		return err
	}

	to := s.attach()
	for _, c := range top.kids {
		to.add(c)
	}
	s.w.count += added
	to.made = true
	to.clsid, to.state, to.created, to.modified = e.CLSID, e.StateBits, e.CreatedFileTime, e.ModifiedFileTime
	if to == s.w.root.node {
		to.created = 0
	}
	return nil
}

// Close writes the file. It reads the content that AddReaderAt and CopyFrom
// left unread, runs the functions given to AddFunc, and does not close the underlying writer. If it fails, what was
// written is not a compound file. Closing again does nothing but return the
// same result, and adding after Close fails with fs.ErrClosed.
func (w *Writer) Close() error {
	return w.CloseContext(context.Background())
}

// CloseContext is Close, stopping with ctx's error when ctx is done.
func (w *Writer) CloseContext(ctx context.Context) error {
	if w.closed || w.err != nil {
		return w.err
	}
	// Set first, so that an AddFunc function cannot change or rewrite the file,
	// and a panic in one is not taken for success.
	w.closed, w.err = true, errUnfinished
	w.err = w.write(ctx)
	return w.err
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (s *StorageWriter) mark(err *error) {
	if s.usable() == nil {
		*err = core.Refused(*err)
	}
}
