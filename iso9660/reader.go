package iso9660

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
)

// The defaults of the reader options.
const (
	defaultMaxDirectory    = 16 << 20
	defaultMaxSystemUse    = 64 << 10
	defaultMaxContinuation = 128 << 20
	maxDescriptors         = 256
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits                                  Limits
	tree                                    Tree
	noRockRidge                             bool
	maxDirectory, maxSystemUse, maxContinue int64
}

// WithLimits sets the limits. The default is the zero Limits.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithTree chooses the tree that is read. The default is TreeAuto. Asking for a
// Joliet tree that the image does not have is an error.
func WithTree(t Tree) ReaderOption {
	return func(c *readerConfig) { c.tree = t }
}

// WithoutRockRidge reads the primary tree as plain ISO 9660: identifiers for
// names and no POSIX attributes, and TreeAuto then prefers a Joliet tree.
func WithoutRockRidge() ReaderOption {
	return func(c *readerConfig) { c.noRockRidge = true }
}

// WithMaxDirectorySize bounds the extent of one directory, which is read into
// memory. Zero means the default of 16 MiB, a negative value no limit.
func WithMaxDirectorySize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxDirectory = n }
}

// WithMaxSystemUseSize bounds the system use entries of one record,
// continuation areas included. Zero means the default of 64 KiB, a negative
// value no limit.
func WithMaxSystemUseSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxSystemUse = n }
}

// WithMaxContinuationBytes bounds the continuation areas read for the whole
// image. Zero means the default of 128 MiB, a negative value no limit.
func WithMaxContinuationBytes(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxContinue = n }
}

// Entry is a file, directory or other entry of an image.
type Entry struct {
	Header
	// Tree is the tree the entry was read from.
	Tree Tree
	// Identifier is the identifier of the entry's directory record as stored,
	// version number and all ("EMPTY.;1").
	Identifier string
	// Flags is the flag byte of the record (ECMA-119 9.1.6).
	Flags byte
	// ExtentLocation is the block number in the record.
	ExtentLocation int64
	// Extents are where a regular file's content is, in order.
	Extents []Extent
	// RecordOffset is where the entry's (first) directory record starts, and
	// Recorded the date in it.
	RecordOffset int64
	Recorded     time.Time
	// Zisofs says that the content is zisofs compressed, which Open refuses.
	// Size is then the stored size.
	Zisofs bool
	// RockRidge holds the rest of the Rock Ridge attributes; nil for an entry
	// read without them.
	RockRidge *RockRidge

	r           *Reader
	parent      *Entry // nil in the root
	interleaved bool
}

// Path returns the identifiers of the entry's records from the root, with '/'
// between them: the path as plain ISO 9660 or Joliet names it.
func (e *Entry) Path() string {
	var ids []string
	for ; e != nil; e = e.parent {
		ids = append(ids, e.Identifier)
	}
	slices.Reverse(ids)
	return strings.Join(ids, "/")
}

// RockRidge holds Rock Ridge attributes that Header has no field for.
type RockRidge struct {
	Mode          int64 // the stored mode, file type bits included
	Links, Serial int64
	Device        uint64 // the 64-bit device number of a PN entry
	Creation      time.Time
	Backup        time.Time
	Expiration    time.Time
	Effective     time.Time
	// Relocated says that the directory was moved to keep the tree shallow and
	// is listed where it belongs.
	Relocated bool
	// ZisofsSize is the uncompressed size of a zisofs file, -1 otherwise.
	ZisofsSize int64
}

// Reader reads an image. It and its entries are safe for concurrent use, as
// far as the input's ReadAt is.
type Reader struct {
	src     core.Source
	closer  io.Closer
	volume  Volume
	entries []*Entry
}

// NewReader opens the image held in the first size bytes of r. It reads the
// volume descriptors and the directory tree, checks them and applies the limits
// before it returns. r must stay usable while the Reader or a file of it is.
func NewReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return NewReaderContext(context.Background(), r, size, opts...)
}

// NewReaderContext is NewReader, stopping with ctx's error when ctx is done.
func NewReaderContext(ctx context.Context, r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	var c readerConfig
	for _, o := range opts {
		o(&c)
	}
	rd := &Reader{src: core.Source{R: r, Size: size, Format: formatName}}
	if err := rd.load(ctx, &c); err != nil {
		return nil, err
	}
	return rd, nil
}

// OpenBytes opens an image held in memory. b must not change while the Reader
// or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) (*Reader, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)), opts...)
}

// OpenFile opens the image at path. Close releases the file.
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

// Probe reports whether the first volume descriptor of r carries the standard
// identifier "CD001". Unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	var b [5]byte
	s := core.Source{R: r, Size: size, Format: formatName}
	return s.ReadFull(b[:], firstDescriptor*sectorSize+1, "") == nil && string(b[:]) == "CD001"
}

// Close releases the file opened by OpenFile, after which content can no
// longer be read. For other readers it does nothing: the input is the caller's.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	c := r.closer
	r.closer = nil
	return c.Close()
}

// Volume returns what the image says about itself.
func (r *Reader) Volume() Volume {
	v := r.volume
	v.Extensions = slices.Clone(v.Extensions)
	return v
}

// Entries iterates over the entries of the tree, every directory in front of
// what it holds and in the order of its records. The root is not listed. The
// errors of an image are reported when the Reader is made, so the error here is
// always nil; it is there for the shape all archive readers share.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		for _, e := range r.entries {
			if !yield(e, nil) {
				return
			}
		}
	}
}

func (r *Reader) invalid(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected}
}

// descriptor is what the walk needs of a primary or supplementary descriptor.
type descriptor struct {
	found  bool
	offset int64
	root   [34]byte
}

// load reads the volume descriptors and then the chosen tree.
func (r *Reader) load(ctx context.Context, c *readerConfig) error {
	if c.tree > TreeJoliet {
		return fmt.Errorf("iso9660: there is no tree %d: %w", uint8(c.tree), fs.ErrInvalid)
	}
	primary, joliet, err := r.descriptors(ctx)
	if err != nil {
		return err
	}
	w := &walker{
		r: r, cfg: c, used: map[int64]uint64{},
		maxDirectory: core.Resolve(c.maxDirectory, defaultMaxDirectory),
		maxSystemUse: core.Resolve(c.maxSystemUse, defaultMaxSystemUse),
		maxContinued: core.Resolve(c.maxContinue, defaultMaxContinuation),
	}
	rockRidge, err := w.detect(ctx, primary)
	if err != nil {
		return err
	}
	r.volume.RockRidge = rockRidge
	tree := c.tree
	if tree == TreeAuto {
		tree = TreePrimary
		if joliet.found && (!rockRidge || c.noRockRidge) {
			tree = TreeJoliet
		}
	}
	d := primary
	if tree == TreeJoliet {
		if !joliet.found {
			return r.invalid(-1, "", "a Joliet volume descriptor")
		}
		d = joliet
	}
	w.tree, w.rockRidge = tree, tree == TreePrimary && rockRidge && !c.noRockRidge
	return w.walk(ctx, d)
}

func (r *Reader) descriptors(ctx context.Context) (primary, joliet descriptor, err error) {
	b := make([]byte, sectorSize)
	for i := range maxDescriptors {
		if err = ctx.Err(); err != nil {
			return
		}
		off := int64(firstDescriptor+i) * sectorSize
		if err = r.src.ReadFull(b, off, "a volume descriptor"); err != nil {
			return
		}
		if string(b[1:6]) != "CD001" {
			err = r.invalid(off, "", `the standard identifier "CD001"`)
			return
		}
		switch b[0] {
		case 255: // terminator
			if !primary.found || b[6] != 1 {
				err = r.invalid(off, "", "a primary volume descriptor and a terminator of version 1")
			}
			return
		case 0: // boot record; El Torito keeps its catalog's block at byte 71
			if string(b[7:30]) == "EL TORITO SPECIFICATION" {
				r.volume.BootCatalog = int64(binary.LittleEndian.Uint32(b[71:]))
			}
		case 1:
			if primary.found {
				continue
			}
			if err = r.primary(b, off); err != nil {
				return
			}
			primary = descriptor{found: true, offset: off, root: [34]byte(b[156:190])}
		case 2:
			// The escape sequences that make a supplementary descriptor Joliet.
			level := 0
			switch string(b[88:91]) {
			case "%/@":
				level = 1
			case "%/C":
				level = 2
			case "%/E":
				level = 3
			}
			if level == 0 || joliet.found {
				continue
			}
			if err = r.blockSize(b, off); err != nil {
				return
			}
			r.volume.Joliet, r.volume.JolietLevel = true, level
			joliet = descriptor{found: true, offset: off, root: [34]byte(b[156:190])}
		}
	}
	err = r.invalid(-1, "", "a volume descriptor set terminator")
	return
}

func (r *Reader) blockSize(b []byte, off int64) error {
	n, ok := both16(b[128:])
	if !ok {
		return r.invalid(off+128, "", "a logical block size whose halves agree")
	}
	if n != sectorSize {
		return &UnsupportedError{Format: formatName, Feature: "a logical block size other than 2048"}
	}
	return nil
}

func (r *Reader) primary(b []byte, off int64) error {
	if err := r.blockSize(b, off); err != nil {
		return err
	}
	blocks, ok := both32(b[80:])
	if !ok {
		return r.invalid(off+80, "", "a volume size whose halves agree")
	}
	text := func(at, n int) string {
		return stream.DecodeName([]byte(strings.TrimRight(string(b[at:at+n]), " \x00")))
	}
	v := &r.volume
	v.SystemID, v.VolumeID, v.VolumeSetID = text(8, 32), text(40, 32), text(190, 128)
	v.PublisherID, v.PreparerID, v.ApplicationID = text(318, 128), text(446, 128), text(574, 128)
	v.Created, v.Modified = volumeTime(b[813:830]), volumeTime(b[830:847])
	v.Blocks = blocks
	return nil
}

// walker reads one directory tree.
type walker struct {
	r                                        *Reader
	cfg                                      *readerConfig
	tree                                     Tree
	rockRidge                                bool
	skip                                     int              // bytes before the entries of a system use field
	used                                     map[int64]uint64 // blocks of directories already read
	maxDirectory, maxSystemUse, maxContinued int64
	continued, total                         int64
}

// record is a directory record (ECMA-119 9.1).
type record struct {
	offset                int64
	extAttr               int64 // blocks of extended attribute record
	block, size           int64
	recorded              time.Time
	flags, unit, gap      byte
	identifier, systemUse []byte
}

// parseRecord reads the record that b starts with, which is at off.
func (r *Reader) parseRecord(b []byte, off int64) (record, error) {
	if len(b) < 34 || int(b[0]) < 34 || int(b[0]) > len(b) || 33+int(b[32]) > int(b[0]) {
		return record{}, r.invalid(off, "", "a directory record")
	}
	b = b[:b[0]]
	block, ok1 := both32(b[2:])
	size, ok2 := both32(b[10:])
	if !ok1 || !ok2 {
		return record{}, r.invalid(off, "", "an extent location and length whose halves agree")
	}
	n := int(b[32])
	rec := record{offset: off, extAttr: int64(b[1]), block: block, size: size, recorded: recordTime(b[18:25]),
		flags: b[25], unit: b[26], gap: b[27], identifier: b[33 : 33+n]}
	// A padding byte follows an identifier of even length (9.1.12).
	if at := 33 + n + 1 - n&1; at < len(b) {
		rec.systemUse = b[at:]
	}
	return rec, nil
}

// detect reports whether the primary tree has Rock Ridge entries: the "."
// record of its root starts them with SP and has PX or names Rock Ridge in ER.
func (w *walker) detect(ctx context.Context, d descriptor) (bool, error) {
	root, err := w.r.parseRecord(d.root[:], d.offset+156)
	if err != nil {
		return false, err
	}
	at := (root.block + root.extAttr) * sectorSize
	var b [255]byte
	n := int(min(int64(len(b)), root.size, max(w.r.src.Size-at, 0)))
	if n == 0 {
		return false, nil // the walk reports what is wrong with the root
	}
	if err := w.r.src.ReadFull(b[:n], at, "the root directory"); err != nil {
		return false, err
	}
	dot, err := w.r.parseRecord(b[:n], at)
	if err != nil || len(dot.systemUse) < 7 || string(dot.systemUse[:2]) != "SP" {
		return false, nil
	}
	u, err := w.parseSystemUse(ctx, dot.systemUse, at, "")
	if err != nil {
		return false, err
	}
	w.continued = 0 // the walk reads these areas again only if it needs them
	if !u.sp || !u.px && !u.rrip {
		return false, nil
	}
	w.skip, w.r.volume.Extensions = u.skip, u.ext
	return true, nil
}

// directory reads the extent of a directory, which no other directory may
// share: that bounds the work and rules out loops.
func (w *walker) directory(rec record, name string) ([]byte, int64, error) {
	at := (rec.block + rec.extAttr) * sectorSize
	if rec.size > w.maxDirectory {
		return nil, 0, &LimitError{Format: formatName, Entry: name, Limit: "MaxDirectorySize", Max: w.maxDirectory, Value: rec.size}
	}
	if err := w.r.src.Check(at, rec.size, "a directory inside the image"); err != nil {
		return nil, 0, err
	}
	for b := at / sectorSize; b < (at+rec.size+sectorSize-1)/sectorSize; b++ {
		if w.used[b/64]&(1<<(b%64)) != 0 {
			return nil, 0, w.r.invalid(rec.offset, name, "a directory extent that no other directory uses")
		}
		w.used[b/64] |= 1 << (b % 64)
	}
	data := make([]byte, rec.size)
	if err := w.r.src.ReadFull(data, at, "a directory"); err != nil {
		return nil, 0, err
	}
	return data, at, nil
}

// frame is a directory being listed.
type frame struct {
	data       []byte
	at         int64 // offset of data in the image
	pos        int
	path       string
	raw        []byte
	entry      *Entry
	moved      bool // records of relocated directories were passed over
	listedFrom int  // len(entries) when the frame was pushed
}

// nextRecord returns the next record of f, or ok false at its end.
func (w *walker) nextRecord(f *frame) (rec record, ok bool, err error) {
	for f.pos < len(f.data) {
		// Records do not cross sectors; zeros fill what is left of one (6.8.1.1).
		left := min(sectorSize-f.pos%sectorSize, len(f.data)-f.pos)
		if f.data[f.pos] == 0 {
			f.pos += left
			continue
		}
		rec, err = w.r.parseRecord(f.data[f.pos:f.pos+left], f.at+int64(f.pos))
		if err != nil {
			return rec, false, err
		}
		f.pos += int(f.data[f.pos])
		return rec, true, nil
	}
	return rec, false, nil
}

func (w *walker) walk(ctx context.Context, d descriptor) error {
	root, err := w.r.parseRecord(d.root[:], d.offset+156)
	if err != nil {
		return err
	}
	data, at, err := w.directory(root, "")
	if err != nil {
		return err
	}
	stack := []*frame{{data: data, at: at}}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := stack[len(stack)-1]
		rec, ok, err := w.nextRecord(f)
		if err != nil {
			return err
		}
		if !ok {
			stack = stack[:len(stack)-1]
			// The directory that only held relocated ones is a device of
			// the writer's, not part of the tree (IEEE P1282 4.1.5).
			if f.moved && len(stack) == 1 && len(w.r.entries) == f.listedFrom {
				w.r.entries = w.r.entries[:f.listedFrom-1]
			}
			continue
		}
		// "." and "..".
		if len(rec.identifier) == 1 && rec.identifier[0] <= 1 {
			continue
		}
		child, err := w.entry(ctx, f, rec)
		if err != nil {
			return err
		}
		if child != nil {
			stack = append(stack, child)
		}
	}
	return nil
}

// identifierText decodes an identifier of the tree being read.
func (w *walker) identifierText(id []byte) string {
	if w.tree != TreeJoliet {
		return stream.DecodeName(id)
	}
	units := make([]uint16, len(id)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(id[2*i:])
	}
	return string(utf16.Decode(units))
}

// withoutVersion cuts the ";1" of a file identifier (ECMA-119 7.5.1).
func withoutVersion(s string) string {
	if i := strings.LastIndexByte(s, ';'); i >= 0 && strings.Trim(s[i+1:], "0123456789") == "" {
		return s[:i]
	}
	return s
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// entry lists the entry of rec, a record of f, and returns the frame of a
// directory to go into.
func (w *walker) entry(ctx context.Context, f *frame, rec record) (*frame, error) {
	isDir := rec.flags&flagDirectory != 0
	identifier := w.identifierText(rec.identifier)
	name := identifier
	if !isDir {
		name = withoutVersion(name)
		if w.tree == TreePrimary {
			name = strings.TrimSuffix(name, ".")
		}
	}
	var raw []byte
	if w.tree == TreePrimary {
		if !isDir {
			raw = bytes.TrimSuffix([]byte(withoutVersion(string(rec.identifier))), []byte("."))
			name = stream.DecodeName(raw)
		} else {
			raw = rec.identifier
		}
	}

	var u *systemUse
	if w.rockRidge {
		area := rec.systemUse
		area = area[min(w.skip, len(area)):]
		var err error
		if u, err = w.parseSystemUse(ctx, area, rec.offset, identifier); err != nil {
			return nil, err
		}
		if u.hasName && len(u.name) > 0 {
			raw, name = u.name, stream.DecodeName(u.name)
		}
		if u.re {
			// Listed where its CL entry is.
			f.moved = true
			return nil, nil
		}
	}

	// A name that is empty once its version is off has nothing to be found by.
	if name == "" {
		return nil, w.r.invalid(rec.offset, f.path, "a file identifier")
	}

	e := &Entry{
		Tree: w.tree, Identifier: identifier, parent: f.entry, Flags: rec.flags,
		ExtentLocation: rec.block, RecordOffset: rec.offset, Recorded: rec.recorded, r: w.r,
		interleaved: rec.unit != 0 || rec.gap != 0,
	}
	e.Name, e.Modified = join(f.path, name), rec.recorded
	if w.tree == TreePrimary {
		e.RawName = raw
		if f.path != "" {
			e.RawName = slices.Concat(f.raw, []byte{'/'}, raw)
		} else {
			e.RawName = bytes.Clone(raw)
		}
	}
	// Checked before the path is kept or gone into.
	if err := core.CheckName(w.cfg.limits, formatName, e.Name); err != nil {
		return nil, err
	}
	if err := core.CheckEntries(w.cfg.limits, formatName, uint64(len(w.r.entries))+1); err != nil {
		return nil, err
	}

	if u != nil && u.cl >= 0 {
		// The directory lives elsewhere; its "." record describes it.
		var err error
		if rec, u, err = w.relocated(ctx, u.cl, e.Name); err != nil {
			return nil, err
		}
		isDir = true
		e.RockRidge = &RockRidge{Relocated: true}
	}

	e.Type = TypeReg
	if isDir {
		e.Type = TypeDir
	}
	if u != nil {
		if err := w.attributes(e, u); err != nil {
			return nil, err
		}
	}
	switch {
	case isDir:
		if rec.flags&flagMultiExtent != 0 {
			return nil, w.r.invalid(rec.offset, e.Name, "a directory in one extent")
		}
		e.Type = TypeDir
		data, at, err := w.directory(rec, e.Name)
		if err != nil {
			return nil, err
		}
		w.r.entries = append(w.r.entries, e)
		return &frame{data: data, at: at, path: e.Name, raw: e.RawName, entry: e,
			listedFrom: len(w.r.entries)}, nil
	default:
		size, err := w.extents(f, e, rec)
		if err != nil {
			return nil, err
		}
		if e.Type == TypeReg {
			e.Size = size
			if err := core.AddSize(w.cfg.limits, formatName, e.Name, uint64(size), &w.total); err != nil {
				return nil, err
			}
		} else {
			e.Extents = nil
		}
	}
	w.r.entries = append(w.r.entries, e)
	return nil, nil
}

// extents collects the pieces of a file: rec and, while the multi-extent flag
// is set, the records that follow with the same identifier (9.1.6).
func (w *walker) extents(f *frame, e *Entry, rec record) (size int64, err error) {
	first := rec
	for {
		if rec.size > 0 {
			at := (rec.block + rec.extAttr) * sectorSize
			if err := w.r.src.Check(at, rec.size, "a file extent inside the image"); err != nil {
				return 0, err
			}
			// Without this, records that point at one extent over and over
			// could claim more than any number holds.
			if size > 1<<62-rec.size {
				return 0, w.r.invalid(rec.offset, e.Name, "a file of a possible size")
			}
			e.Extents = append(e.Extents, Extent{rec.block + rec.extAttr, rec.size})
			size += rec.size
		}
		if rec.flags&flagMultiExtent == 0 {
			return size, nil
		}
		next, ok, err := w.nextRecord(f)
		if err != nil {
			return 0, err
		}
		if !ok || !bytes.Equal(next.identifier, first.identifier) || next.flags&flagDirectory != 0 {
			return 0, w.r.invalid(rec.offset, e.Name, "the next extent of a file")
		}
		e.interleaved = e.interleaved || next.unit != 0 || next.gap != 0
		rec = next
	}
}

// relocated reads the "." record of the directory at block.
func (w *walker) relocated(ctx context.Context, block int64, name string) (record, *systemUse, error) {
	at := block * sectorSize
	var b [255]byte
	n := int(min(int64(len(b)), max(w.r.src.Size-at, 0)))
	if err := w.r.src.Check(at, int64(max(n, 34)), "a relocated directory inside the image"); err != nil {
		return record{}, nil, err
	}
	if err := w.r.src.ReadFull(b[:n], at, "a relocated directory"); err != nil {
		return record{}, nil, err
	}
	dot, err := w.r.parseRecord(b[:n], at)
	if err != nil {
		return record{}, nil, err
	}
	if len(dot.identifier) != 1 || dot.identifier[0] != 0 || dot.flags&flagDirectory == 0 {
		return record{}, nil, w.r.invalid(at, name, "a relocated directory")
	}
	u, err := w.parseSystemUse(ctx, dot.systemUse[min(w.skip, len(dot.systemUse)):], at, name)
	if err != nil {
		return record{}, nil, err
	}
	dot.block, dot.extAttr = block, 0
	return dot, u, nil
}

// attributes fills e from its Rock Ridge entries.
func (w *walker) attributes(e *Entry, u *systemUse) error {
	rr := e.RockRidge
	if rr == nil {
		rr = &RockRidge{}
		e.RockRidge = rr
	}
	rr.Mode, rr.Links, rr.Serial, rr.Device, rr.ZisofsSize = u.mode, u.links, u.serial, u.device, u.zisofs
	rr.Creation, rr.Backup, rr.Expiration, rr.Effective = u.times[0], u.times[4], u.times[5], u.times[6]
	e.Zisofs = u.zisofs >= 0
	if !u.times[1].IsZero() {
		e.Modified = u.times[1]
	}
	e.Accessed, e.Changed = u.times[2], u.times[3]
	if u.px {
		e.UID, e.GID = u.uid, u.gid
		if e.UnixMode = u.mode & 0o7777; e.UnixMode == 0 {
			e.UnixMode = NoPermissions
		}
		if e.Type != TypeDir {
			switch u.mode & modeType {
			case modeSymlink:
				e.Type = TypeSymlink
			case modeChar:
				e.Type = TypeChar
			case modeBlock:
				e.Type = TypeBlock
			case modeFifo:
				e.Type = TypeFifo
			case modeSocket:
				e.Type = TypeSocket
			}
		}
	}
	if u.pn && (e.Type == TypeChar || e.Type == TypeBlock) {
		// RRIP leaves the form of the number to the system. A small high word
		// of zero with a large low word is Linux's older 8 and 8 bits.
		high, low := int64(u.device>>32), int64(u.device&0xFFFFFFFF)
		if high == 0 && low > 0xFF {
			high, low = low>>8, low&0xFF
		}
		e.DevMajor, e.DevMinor = high, low
	}
	if e.Type == TypeSymlink && u.hasLink {
		decoded := make([]string, len(u.link))
		for i, c := range u.link {
			decoded[i] = stream.DecodeName(c)
		}
		e.RawLinkname, e.Linkname = bytes.Join(u.link, []byte{'/'}), strings.Join(decoded, "/")
		if len(u.link) == 1 && len(u.link[0]) == 0 {
			e.RawLinkname, e.Linkname = []byte{'/'}, "/"
		}
		return core.CheckNameLength(w.cfg.limits, formatName, len(e.RawLinkname))
	}
	return nil
}

// extentReader presents the extents of a file as one.
type extentReader struct {
	ctx   context.Context
	entry *Entry
}

// ReadAt implements io.ReaderAt over off within the file's size.
func (x extentReader) ReadAt(p []byte, off int64) (int, error) {
	if err := x.ctx.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, ext := range x.entry.Extents {
		if off >= ext.Length {
			off -= ext.Length
			continue
		}
		m := int(min(int64(len(p)-n), ext.Length-off))
		if err := x.entry.r.src.ReadFull(p[n:n+m], ext.Block*sectorSize+off, "file content"); err != nil {
			return n, err
		}
		n, off = n+m, 0
		if n == len(p) {
			return n, nil
		}
	}
	return n, io.EOF
}

type content struct {
	*io.SectionReader
	closed atomic.Bool
}

func (c *content) Read(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, os.ErrClosed
	}
	return c.SectionReader.Read(p)
}

// Seek implements io.Seeker.
func (c *content) Seek(offset int64, whence int) (int64, error) {
	if c.closed.Load() {
		return 0, os.ErrClosed
	}
	return c.SectionReader.Seek(offset, whence)
}

// ReadAt implements io.ReaderAt.
func (c *content) ReadAt(p []byte, off int64) (int, error) {
	if c.closed.Load() {
		return 0, os.ErrClosed
	}
	return c.SectionReader.ReadAt(p, off)
}

// Close implements io.Closer.
func (c *content) Close() error {
	c.closed.Store(true)
	return nil
}

// Open returns the file's content, which is empty for anything but a regular
// file. The result is also an io.Seeker and an io.ReaderAt, and results are
// independent of each other. Zisofs and interleaved files are refused with an
// UnsupportedError.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads fail with ctx's error once ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	feature := ""
	switch {
	case e.r == nil:
		feature = "content of an Entry that no Reader returned"
	case e.Zisofs:
		feature = "zisofs compressed content"
	case e.interleaved:
		feature = "interleaved files"
	}
	if feature != "" {
		return nil, &UnsupportedError{Format: formatName, Entry: e.Name, Feature: feature}
	}
	var size int64
	for _, x := range e.Extents {
		size += x.Length
	}
	return &content{SectionReader: io.NewSectionReader(extentReader{ctx, e}, 0, size)}, nil
}

// Append appends the file's whole content to dst and returns the extended
// slice. On error it returns dst as it was passed.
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
