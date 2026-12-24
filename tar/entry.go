package tar

import (
	"context"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// Entry is an entry of an archive being read.
type Entry struct {
	Header
	// Format is the dialect: pax when pax records apply to the entry, else
	// what the header's magic says.
	Format Format
	// Offset is where the entry starts, the extended headers that describe it
	// included.
	Offset int64
	// DataOffset is where the content stored for the entry starts.
	DataOffset int64
	// StoredSize is the number of content bytes in the archive: less than Size
	// for a sparse file, and the listing's length for TypeGNUDumpDir.
	StoredSize int64
	// Sparse says how holes are recorded; NotSparse for a file without any.
	Sparse SparseFormat
	// SparseRegions lists the data of a sparse file, in order.
	SparseRegions []SparseRegion
	// GlobalRecords holds the pax global records in force for this entry. It is
	// shared between entries and must not be changed. PaxRecords override it.
	GlobalRecords map[string]string
	// Stored holds fields of the main header block as stored, before long
	// names and pax records replace them.
	Stored StoredHeader

	reader  *Reader
	data    int64          // offset of the content, fixed when read
	size    int64          // content length
	regions []SparseRegion // private copy; nil when dense
}

// StoredHeader holds fields of a header block as stored.
type StoredHeader struct {
	// Name is the name field, with the ustar prefix joined to it.
	Name     []byte
	Linkname []byte
	Size     int64
	Checksum int64
	// Magic and Version are the 6 and 2 bytes that tell the dialects apart.
	Magic, Version string
}

// entry builds the entry of the header in r.block and leaves the source at its
// content.
func (r *Reader) entry(ctx context.Context, p *pending, off, size int64) (*Entry, error) {
	h := &r.block
	stored := StoredHeader{
		Name:     slices.Clone(cString(h[0:100])),
		Linkname: slices.Clone(cString(h[157:257])),
		Size:     size,
		Magic:    string(h[257:263]),
		Version:  string(h[263:265]),
	}
	stored.Checksum, _ = parseNumber(h[148:156])
	e := &Entry{Offset: p.offset, Stored: stored, reader: r}
	switch {
	case stored.Magic == "ustar\x00":
		e.Format = FormatUSTAR
		if prefix := cString(h[345:500]); len(prefix) > 0 {
			e.Stored.Name = append(append(slices.Clone(prefix), '/'), stored.Name...)
		}
	case stored.Magic == "ustar " && stored.Version == " \x00":
		e.Format = FormatGNU
	default:
		e.Format = FormatV7
	}

	typ := Type(h[156])
	if typ == 0 {
		typ = TypeReg
	}
	e.Type = typ
	bad := func(what string) error { return r.formatError(off, decodeName(e.Stored.Name), what) }
	number := func(field []byte, dst *int64, what string) error {
		v, ok := parseNumber(field)
		if !ok || v < 0 {
			return bad(what)
		}
		*dst = v
		return nil
	}
	if number(h[100:108], &e.UnixMode, "") != nil || number(h[108:116], &e.UID, "") != nil ||
		number(h[116:124], &e.GID, "") != nil {
		return nil, bad("a mode, user id and group id")
	}
	if e.UnixMode == 0 {
		e.UnixMode = NoPermissions
	}
	mtime, ok := parseNumber(h[136:148])
	if !ok || !validSeconds(mtime) {
		return nil, bad("a modification time")
	}
	e.Modified = time.Unix(mtime, 0).UTC()
	if e.Format != FormatV7 {
		e.Uname = decodeName(cString(h[265:297]))
		e.Gname = decodeName(cString(h[297:329]))
		if typ == TypeChar || typ == TypeBlock {
			if number(h[329:337], &e.DevMajor, "") != nil || number(h[337:345], &e.DevMinor, "") != nil {
				return nil, bad("device numbers")
			}
		}
	}
	if e.Format == FormatGNU {
		if !gnuTime(h[345:357], &e.Accessed) || !gnuTime(h[357:369], &e.Changed) {
			return nil, bad("access and change times")
		}
	}

	rawName, rawLink := e.Stored.Name, e.Stored.Linkname
	if p.longName != nil {
		rawName = p.longName
	}
	if p.longLink != nil {
		rawLink = p.longLink
	}

	// pax records replace header fields (POSIX pax, "pax Extended Header").
	if p.pax {
		e.PaxRecords = make(map[string]string, len(p.records))
		for _, rec := range p.records {
			e.PaxRecords[rec.key] = rec.value
		}
	}
	if len(r.global) > 0 {
		e.GlobalRecords = r.global
		r.globalShared = true
	}
	if p.pax || e.GlobalRecords != nil {
		e.Format = FormatPAX
	}
	if v, ok := e.record("path"); ok {
		if err := core.CheckNameLength(r.cfg.limits, formatName, len(v)); err != nil {
			return nil, err
		}
		rawName = []byte(v)
	}
	if v, ok := e.record("linkpath"); ok {
		if err := core.CheckNameLength(r.cfg.limits, formatName, len(v)); err != nil {
			return nil, err
		}
		rawLink = []byte(v)
	}
	if v := e.PaxRecords["GNU.sparse.name"]; v != "" {
		rawName = []byte(v)
	}
	for _, f := range []struct {
		key string
		dst *string
	}{{"uname", &e.Uname}, {"gname", &e.Gname}} {
		if v, ok := e.record(f.key); ok {
			// Bounded like a name: a global record is repeated in every entry.
			if err := core.CheckNameLength(r.cfg.limits, formatName, len(v)); err != nil {
				return nil, err
			}
			if !utf8.ValidString(v) {
				v = decodeName([]byte(v))
			}
			*f.dst = v
		}
	}
	for _, f := range []struct {
		key string
		dst *int64
	}{{"uid", &e.UID}, {"gid", &e.GID}, {"size", &size}} {
		if v, ok := e.record(f.key); ok {
			n, ok := parseDecimal(v)
			if !ok {
				return nil, bad("a number in the pax " + f.key + " record")
			}
			*f.dst = n
		}
	}
	for _, f := range []struct {
		key string
		dst *time.Time
	}{{"mtime", &e.Modified}, {"atime", &e.Accessed}, {"ctime", &e.Changed}} {
		if v, ok := e.record(f.key); ok {
			t, ok := parseTime(v)
			if !ok {
				return nil, bad("a time in the pax " + f.key + " record")
			}
			*f.dst = t
		}
	}

	for _, raw := range [][]byte{rawName, rawLink} {
		if err := core.CheckNameLength(r.cfg.limits, formatName, len(raw)); err != nil {
			return nil, err
		}
	}
	e.RawName, e.Name = slices.Clone(rawName), decodeName(rawName)
	e.RawLinkname, e.Linkname = slices.Clone(rawLink), decodeName(rawLink)
	if err := core.CheckName(r.cfg.limits, formatName, e.Name); err != nil {
		return nil, err
	}
	if err := core.CheckEntries(r.cfg.limits, formatName, uint64(r.entries)+1); err != nil {
		return nil, err
	}
	r.entries++

	// Links, devices, directories and FIFOs have no content whatever their size field says.
	file := true
	switch typ {
	case TypeLink, TypeSymlink, TypeChar, TypeBlock, TypeDir, TypeFifo:
		size, file = 0, false
	case TypeGNUDumpDir:
		file = false
	default:
		file = !strings.HasSuffix(e.Name, "/")
	}
	e.StoredSize = size
	content := size // stored bytes from here on
	if file {
		e.Size = size
		if err := r.sparse(ctx, p, e, &content); err != nil {
			return nil, err
		}
	}
	if err := core.AddSize(r.cfg.limits, formatName, e.Name, uint64(e.Size), &r.total); err != nil {
		return nil, err
	}
	if r.seeker != nil && (content > r.size-r.pos || padding(content) > r.size-r.pos-content) {
		return nil, r.truncated(r.size, e.Name, "entry content")
	}
	e.DataOffset, e.data, e.size = r.pos, r.pos, e.Size
	if e.Sparse != NotSparse {
		e.regions = slices.Clone(e.SparseRegions)
	}
	r.stored, r.left, r.pad, r.current = content, content, padding(content), e
	return e, nil
}

// record looks a pax key up: the entry's own records, else the global ones. An
// empty value removes the key.
func (e *Entry) record(key string) (string, bool) {
	v, ok := e.PaxRecords[key]
	if !ok {
		v = e.GlobalRecords[key]
	}
	return v, v != ""
}

// Records returns a new map of the pax records in force for the entry: the
// global records overridden by its own, without removed keys.
func (e *Entry) Records() map[string]string {
	m := make(map[string]string, len(e.GlobalRecords)+len(e.PaxRecords))
	for _, src := range []map[string]string{e.GlobalRecords, e.PaxRecords} {
		for k, v := range src {
			if v == "" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
	}
	return m
}

// Open returns the entry's content; the holes of a sparse file read as zeros.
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := e.reader
	if r == nil {
		return nil, &UnsupportedError{Format: formatName, Entry: e.Name, Feature: "content of an Entry that no Reader returned"}
	}
	c := content{ctx: ctx, entry: e, size: e.size, regions: e.regions}
	if e.regions != nil {
		c.phys = make([]int64, len(e.regions))
		var at int64
		for i, g := range e.regions {
			c.phys[i], at = at, at+g.Length
		}
	}
	if r.ra != nil {
		return &seekContent{c}, nil
	}
	if e.size > 0 && (r.current != e || r.left != r.stored) {
		return nil, &UnsupportedError{Format: formatName, Entry: e.Name,
			Feature: "reading an entry again, or after Next, from a source that cannot seek"}
	}
	return &c, nil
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
	out := dst
	for left := e.size; left > 0; {
		// Growth follows what was read: a size is not proof of content.
		n := int(min(left, max(64<<10, int64(len(out)-len(dst)))))
		out = slices.Grow(out, n)
		if _, err := io.ReadFull(rc, out[len(out):len(out)+n]); err != nil {
			return dst, err
		}
		out = out[:len(out)+n]
		left -= int64(n)
	}
	return out, nil
}

var errClosed = core.ClosedError("tar: read of a closed entry")

// content reads an entry from the Reader's source in stored order.
type content struct {
	ctx     context.Context
	entry   *Entry
	size    int64
	pos     int64
	regions []SparseRegion
	phys    []int64 // where each region's data starts in the stored content
	closed  uint32  // 1 after Close; read and set atomically
}

// Read implements io.Reader.
func (c *content) Read(p []byte) (int, error) {
	if atomic.LoadUint32(&c.closed) != 0 {
		return 0, errClosed
	}
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	if c.pos >= c.size {
		return 0, io.EOF
	}
	r := c.entry.reader
	if r.ra == nil {
		if r.current != c.entry {
			return 0, errClosed
		}
		if r.err != nil {
			return 0, r.err
		}
	}
	if int64(len(p)) > c.size-c.pos {
		p = p[:c.size-c.pos]
	}
	at := c.pos
	if c.regions != nil {
		i := sort.Search(len(c.regions), func(i int) bool { return c.regions[i].Offset+c.regions[i].Length > c.pos })
		if i == len(c.regions) || c.regions[i].Offset > c.pos {
			end := c.size
			if i < len(c.regions) {
				end = c.regions[i].Offset
			}
			n := int(min(int64(len(p)), end-c.pos))
			clear(p[:n])
			c.pos += int64(n)
			return n, nil
		}
		g := c.regions[i]
		if left := g.Offset + g.Length - c.pos; int64(len(p)) > left {
			p = p[:left]
		}
		at = c.phys[i] + c.pos - g.Offset
	}

	if r.ra != nil {
		n, err := r.ra.ReadAt(p, r.base+c.entry.data+at)
		c.pos += int64(n)
		switch {
		case n == len(p):
			return n, nil
		case err == nil || err == io.EOF:
			return n, r.truncated(c.entry.data+at+int64(n), c.entry.Name, "entry content")
		}
		return n, err
	}
	// Another reader of this entry may have consumed the stream.
	if at != r.stored-r.left {
		return 0, errClosed
	}
	n, err := r.src.Read(p)
	r.pos += int64(n)
	r.left -= int64(n)
	c.pos += int64(n)
	if err == io.EOF {
		err = nil
		if r.left > 0 {
			err = r.truncated(r.pos, c.entry.Name, "entry content")
		}
	}
	if err != nil {
		r.err = err
	}
	return n, err
}

// Close implements io.Closer.
func (c *content) Close() error {
	atomic.StoreUint32(&c.closed, 1)
	return nil
}

// seekContent reads an entry from a source with random access.
type seekContent struct{ content }

// Seek implements io.Seeker.
func (c *seekContent) Seek(offset int64, whence int) (int64, error) {
	if atomic.LoadUint32(&c.closed) != 0 {
		return 0, errClosed
	}
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += c.pos
	case io.SeekEnd:
		offset += c.size
	default:
		return 0, errors.New("tar: invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("tar: seek before the start of an entry")
	}
	c.pos = offset
	return offset, nil
}
