package iso9660

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
)

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	level             int
	joliet, rockRidge bool
	volume            Volume
	defaultTime       time.Time
	spool             io.ReadWriteSeeker
}

// WithLevel sets the interchange level of the plain identifiers (ECMA-119 10):
// 1 cuts them to 8.3, 2 to 30 characters, and 3, the default, also allows files
// of 4 GiB and more, in several extents. Real names travel in Joliet and Rock
// Ridge. Any other value is reported by the first call that writes.
func WithLevel(level int) WriterOption {
	return func(c *writerConfig) { c.level = level }
}

// WithJoliet says whether a Joliet tree is written, which it is by default.
func WithJoliet(write bool) WriterOption {
	return func(c *writerConfig) { c.joliet = write }
}

// WithRockRidge says whether Rock Ridge entries are written, which they are by
// default. Symbolic links, devices, pipes and sockets need them.
func WithRockRidge(write bool) WriterOption {
	return func(c *writerConfig) { c.rockRidge = write }
}

// WithVolume sets the identifiers and dates of the volume. The other fields of
// v are ignored. An identifier longer than its field, or with a NUL, is
// reported by the first call that writes. The default has "CDROM" for the
// volume identifier and nothing else.
func WithVolume(v Volume) WriterOption {
	return func(c *writerConfig) { c.volume = v }
}

// WithDefaultTime sets the time of entries with a zero Modified and of the
// directories that only appear in the paths of others. The default is the
// start of 1970.
func WithDefaultTime(t time.Time) WriterOption {
	return func(c *writerConfig) { c.defaultTime = t }
}

// WithSpool makes the Writer hold file content in f instead of in memory, from
// f's current position on, which is what an image too large for memory needs.
// Close reads it back. The caller owns f, which the Writer neither closes nor
// truncates.
func WithSpool(f io.ReadWriteSeeker) WriterOption {
	return func(c *writerConfig) { c.spool = f }
}

// Writer writes an image. Files and directories may be added in any order; the
// directories a path goes through need not be added. The image is written when
// the Writer is closed, so file content is held until then, in memory or in the
// WithSpool file. A Writer is not safe for concurrent use. The same calls and
// options give the same bytes.
//
// One file is written at a time: starting another entry, or closing the Writer,
// closes the one still open and reports its error. A Header passed to a method
// is neither changed nor retained.
type Writer struct {
	cfg    writerConfig
	out    stream.Output
	root   *node
	data   stream.Spool // file content, each file filled to a whole sector
	files  []*inode     // those with content, in the order written
	open   *entryWriter
	dirs   int
	inodes int64
	closed bool
}

// node is a name in the tree.
type node struct {
	name     string // decoded, one component
	raw      []byte // as stored in Rock Ridge
	parent   *node
	children []*node
	subdirs  int // how many of them are directories
	byStored map[string]*node
	byName   map[string]*node // the first of each decoded name
	inode    *inode
	implied  bool // a directory no entry described

	// Set while the image is laid out.
	trees [2]placed
}

// placed is what one tree holds about a node.
type placed struct {
	id     []byte      // identifier
	order  []*node     // children in record order
	block  int64       // of a directory
	size   int64       // of a directory, in bytes
	number int         // of a directory in the path table
	self   [3][][]byte // continuation layout of ".", ".." and the node's record
}

// inode is what the names of one file share.
type inode struct {
	typ           Type
	mode          int64
	uid, gid      int64
	mtime, atime  time.Time
	ctime         time.Time
	major, minor  int64
	target        [][]byte // components of a link target
	serial, links int64
	size          int64
	offset        int64 // of the content in data
}

// NewWriter returns a Writer on w. Close must be called, which writes the
// image; nothing is written before.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	iw := &Writer{out: stream.Output{W: w}, cfg: writerConfig{level: 3, joliet: true, rockRidge: true}}
	for _, o := range opts {
		o(&iw.cfg)
	}
	c := &iw.cfg
	if c.defaultTime.IsZero() {
		c.defaultTime = time.Unix(0, 0).UTC()
	}
	if c.volume.VolumeID == "" {
		c.volume.VolumeID = "CDROM"
	}
	fail := func(what string) { iw.out.Err = fmt.Errorf("iso9660: %s: %w", what, fs.ErrInvalid) }
	if c.level < 1 || c.level > 3 {
		fail("there is no interchange level " + strconv.Itoa(c.level))
	}
	if err := checkVolume(&c.volume, c.defaultTime); err != nil {
		iw.out.Err = err
	}
	iw.root = &node{inode: iw.directory()}
	if c.spool != nil && iw.out.Err == nil {
		iw.out.Err = iw.data.SetFile(c.spool)
	}
	return iw
}

// checkVolume reports what of v and t does not fit a volume descriptor.
func checkVolume(v *Volume, t time.Time) error {
	for _, f := range []struct {
		value string
		size  int
	}{{v.VolumeID, 32}, {v.SystemID, 32}, {v.VolumeSetID, 128}, {v.PublisherID, 128}, {v.PreparerID, 128},
		{v.ApplicationID, 128}} {
		if len(f.value) > f.size || strings.IndexByte(f.value, 0) >= 0 {
			return fmt.Errorf("iso9660: volume identifier %s does not fit its field: %w", strconv.Quote(f.value), fs.ErrInvalid)
		}
	}
	for _, t := range []time.Time{t, v.Created, v.Modified} {
		if !t.IsZero() && !validTime(t) {
			return fmt.Errorf("iso9660: a time outside the years 1900 to 2155: %w", fs.ErrInvalid)
		}
	}
	return nil
}

// Volume returns the identifiers and dates that Close will write.
func (w *Writer) Volume() Volume { return w.cfg.volume }

// SetVolume replaces the identifiers and dates that WithVolume sets, under the
// same rules. One that does not fit is ErrHeader, and changes nothing.
func (w *Writer) SetVolume(v Volume) (err error) {
	defer w.mark(&err)
	if w.closed {
		return errWriterClosed
	}
	if v.VolumeID == "" {
		v.VolumeID = "CDROM"
	}
	if err := checkVolume(&v, time.Time{}); err != nil {
		return err
	}
	w.cfg.volume = v
	return nil
}

// directory returns the inode of a directory nothing is said about.
func (w *Writer) directory() *inode {
	w.inodes++
	return &inode{typ: TypeDir, mode: modeDir | 0o755, mtime: w.cfg.defaultTime, serial: w.inodes}
}

var errWriterClosed = errors.New("iso9660: write to a closed writer or entry")

// Create starts an entry whose content is then written to the result. A regular
// file takes exactly h.Size bytes; closing the result earlier is an error that
// leaves the image unusable. Other entries take no content.
//
// A Header that cannot be written leaves the Writer usable. A name with an
// empty, "." or ".." component or a NUL, a name already taken, a link to a
// file that was not written and a value too large for its field are ErrHeader;
// an entry that needs Rock Ridge when it is left out is an UnsupportedError.
func (w *Writer) Create(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	return w.create(h, h.Size)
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

// AddFrom writes a whole entry whose h.Size bytes of content are read from r;
// more that r holds is left unread.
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
	e, err := w.create(h, size)
	if err != nil {
		return err
	}
	if err := stream.Copy(ctx, e, r, size); err != nil {
		return w.fail(err)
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

func headerError(h *Header, reason string) error {
	return core.HeaderError("iso9660", "entry %s: %s", strconv.Quote(h.Name), reason)
}

// components splits a path and returns the decoded and stored form of each
// component. The stored bytes come from raw where the name is still theirs,
// which needs raw to have as many components.
func components(path string, raw []byte) (names []string, stored [][]byte) {
	names = strings.Split(path, "/")
	var parts []string
	if len(raw) > 0 {
		parts = strings.Split(string(raw), "/")
	}
	for i, n := range names {
		var r []byte
		if len(parts) == len(names) {
			r = []byte(parts[i])
		}
		stored = append(stored, stream.StoredName(n, r))
	}
	return names, stored
}

// lookup returns the node of a path, or nil.
func (w *Writer) lookup(path string) *node {
	n := w.root
	for _, c := range strings.Split(path, "/") {
		if n = n.byName[c]; n == nil {
			return nil
		}
	}
	return n
}

// child adds a node under dir. Names are told apart by their stored bytes.
func (dir *node) child(name string, raw []byte, in *inode) *node {
	n := &node{name: name, raw: raw, parent: dir, inode: in}
	if dir.byStored == nil {
		dir.byStored, dir.byName = map[string]*node{}, map[string]*node{}
	}
	dir.byStored[string(raw)] = n
	if _, ok := dir.byName[name]; !ok {
		dir.byName[name] = n
	}
	dir.children = append(dir.children, n)
	if in.typ == TypeDir {
		dir.subdirs++
	}
	return n
}

// find returns the directory that a component of a path means: the child
// stored as raw, or, for a component given only in decoded form, the first of
// that name.
func (dir *node) find(name string, raw []byte) *node {
	if n := dir.byStored[string(raw)]; n != nil {
		return n
	}
	if name == string(raw) {
		return dir.byName[name]
	}
	return nil
}

// newInode makes the inode of an entry that is not a hard link.
func (w *Writer) newInode(h *Header, typ Type, size int64) (*inode, error) {
	in := &inode{typ: typ, uid: h.UID, gid: h.GID, size: size, mtime: h.Modified, atime: h.Accessed, ctime: h.Changed}
	mode := h.UnixMode & 0o7777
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
	types := [...]int64{TypeReg: modeReg, TypeDir: modeDir, TypeSymlink: modeSymlink, TypeChar: modeChar,
		TypeBlock: modeBlock, TypeFifo: modeFifo, TypeSocket: modeSocket}
	in.mode = types[typ] | mode
	if in.mtime.IsZero() {
		in.mtime = w.cfg.defaultTime
	}
	for _, t := range []time.Time{in.mtime, in.atime, in.ctime} {
		if !t.IsZero() && !validTime(t) {
			return nil, headerError(h, "a time outside the years 1900 to 2155")
		}
	}
	const most = 1<<32 - 1
	if h.UID < 0 || h.UID > most || h.GID < 0 || h.GID > most {
		return nil, headerError(h, "user or group id out of range")
	}
	switch typ {
	case TypeChar, TypeBlock:
		in.major, in.minor = h.DevMajor, h.DevMinor
		if in.major < 0 || in.major > most || in.minor < 0 || in.minor > most {
			return nil, headerError(h, "device number out of range")
		}
		// A PN entry with no high word and a large low word means Linux's
		// form of the number.
		if in.major == 0 && in.minor > 0xFF {
			return nil, headerError(h, "a device of major number 0 has a minor number of at most 255")
		}
	case TypeSymlink:
		names, stored := components(h.Linkname, h.RawLinkname)
		if h.Linkname == "" || strings.IndexByte(h.Linkname, 0) >= 0 || len(h.Linkname) > 1<<16 {
			return nil, headerError(h, "a link target is empty, too long or has a NUL")
		}
		// A leading '/' is the root component, a trailing or doubled one
		// says nothing.
		for i, s := range stored {
			if len(s) > 0 || i == 0 && names[0] == "" {
				in.target = append(in.target, s)
			}
		}
	}
	return in, nil
}

// create checks and places an entry. Everything is checked before the tree is
// changed, so that a refused header leaves the image as it was.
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
	typ := h.kind()
	if typ > TypeLink {
		return nil, headerError(h, "unknown type")
	}
	if !w.cfg.rockRidge && typ != TypeReg && typ != TypeDir && typ != TypeLink {
		return nil, &UnsupportedError{Format: formatName, Entry: h.Name, Feature: "this kind of entry without Rock Ridge"}
	}
	path, raw := h.Name, h.RawName
	if typ == TypeDir {
		path, raw = strings.TrimRight(path, "/"), bytes.TrimRight(raw, "/")
	}
	if len(path) > 1<<16 || strings.IndexByte(path, 0) >= 0 {
		return nil, headerError(h, "a name is too long or has a NUL")
	}
	names, stored := components(path, raw)
	for _, c := range names {
		if c == "" || c == "." || c == ".." {
			return nil, headerError(h, `a name has an empty, "." or ".." component`)
		}
	}

	// Walk what exists of the path.
	dir, depth := w.root, 0
	for ; depth < len(names)-1; depth++ {
		next := dir.find(names[depth], stored[depth])
		if next == nil {
			break
		}
		if next.inode.typ != TypeDir {
			return nil, headerError(h, "a file is in the way of the path")
		}
		dir = next
	}
	var old *node
	if depth == len(names)-1 {
		old = dir.byStored[string(stored[depth])]
	}
	if old != nil && !(typ == TypeDir && old.implied) {
		return nil, headerError(h, "the name is taken")
	}

	var in *inode
	switch typ {
	case TypeLink:
		target := w.lookup(h.Linkname)
		if target == nil || target.inode.typ == TypeDir {
			return nil, headerError(h, "a link needs a file written before it")
		}
		in, size = target.inode, 0
	default:
		if typ != TypeReg {
			size = 0
		} else if size < 0 || size > 1<<62 || w.cfg.level < 3 && size > 1<<32-1 {
			return nil, headerError(h, "the size does not fit the interchange level")
		}
		var err error
		if in, err = w.newInode(h, typ, size); err != nil {
			return nil, err
		}
	}
	// A path table numbers directories with 16 bits.
	if made := len(names) - 1 - depth; w.dirs+made+1 >= 0xFFFF && (made > 0 || typ == TypeDir) {
		return nil, headerError(h, "too many directories")
	}

	for ; depth < len(names)-1; depth++ {
		dir = dir.child(names[depth], stored[depth], w.directory())
		dir.implied = true
		w.dirs++
	}
	switch {
	case old != nil: // a directory that was only implied is now described
		in.serial = old.inode.serial
		old.inode, old.implied = in, false
	default:
		if typ != TypeLink {
			w.inodes++
			in.serial = w.inodes
		}
		in.links++
		dir.child(names[depth], stored[depth], in)
		if typ == TypeDir {
			w.dirs++
		}
	}

	e := &entryWriter{w: w, name: h.Name, left: size}
	if typ == TypeReg && size > 0 {
		in.offset = w.data.Len()
		w.files = append(w.files, in)
	}
	w.open = e
	return e, nil
}

// entryWriter takes the content of one file.
type entryWriter struct {
	w      *Writer
	name   string
	left   int64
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
		if _, err := e.w.data.Write(p); err != nil {
			return 0, e.w.fail(err)
		}
		e.left -= int64(len(p))
	}
	return len(p), tooLong
}

// Close fills the file's last sector.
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
		e.err = e.w.fail(fmt.Errorf("iso9660: entry %q closed %d bytes short of its size: %w",
			e.name, e.left, io.ErrUnexpectedEOF))
	default:
		if rest := e.w.data.Len() % sectorSize; rest != 0 {
			if _, err := e.w.data.Write(make([]byte, sectorSize-rest)); err != nil {
				e.err = e.w.fail(err)
			}
		}
	}
	return e.err
}

// Close writes the image. It does not close the underlying writer. Further
// calls return the same result.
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
	if err := w.assemble(ctx); err != nil {
		return w.fail(err)
	}
	w.closed = true
	w.root, w.files, w.data = nil, nil, stream.Spool{}
	return nil
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (w *Writer) mark(err *error) {
	if w.out.Err == nil && !w.closed {
		*err = core.Refused(*err)
	}
}
