package onearchive

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
)

// Each copy method compares the Entry with what reading gave, and takes into
// the format's header only what was changed or passes through unchanged.

// renamed returns the new name of an entry whose stored name was old, keeping
// the separator that ends a directory's.
func renamed(old, name string) string {
	if strings.HasSuffix(old, "/") && !strings.HasSuffix(name, "/") {
		return name + "/"
	}
	return name
}

func (t *tarWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*tar.Entry)
	if !ok {
		return false, nil
	}
	h, was := s.Header, tarEntry(s)
	if e.Name != was.Name {
		h.Name, h.RawName = renamed(h.Name, e.Name), nil
	}
	if e.Linkname != was.Linkname {
		h.Linkname, h.RawLinkname = e.Linkname, nil
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.UnixMode = unixMode(e, tar.NoPermissions)
	}
	h.Modified, h.Accessed, h.Changed = e.Modified, e.Accessed, e.Changed
	h.UID, h.GID, h.Uname, h.Gname = e.UID, e.GID, e.Uname, e.Gname
	h.DevMajor, h.DevMinor = e.DevMajor, e.DevMinor
	// Content is read with the holes of a sparse file filled in, and a type
	// that POSIX does not define holds a file.
	if e.sparse || h.Type == tar.TypeGNUSparse || h.Size > 0 && h.Type != 0 && h.Type != tar.TypeReg && h.Type != tar.TypeContiguous {
		h.Type = tar.TypeReg
	}
	if err := t.setGlobals(e.globals); err != nil {
		return true, refused(err)
	}
	return true, transfer(ctx, e, h.Size, func() (io.WriteCloser, error) { return t.w.Create(&h) })
}

// setGlobals brings the global pax records in force to those of the entry
// being copied, writing only what changes.
func (t *tarWriter) setGlobals(records map[string]string) error {
	if maps.Equal(records, t.globals) {
		return nil
	}
	change := map[string]string{}
	for k, v := range records {
		if t.globals[k] != v {
			change[k] = v
		}
	}
	for k := range t.globals {
		if _, ok := records[k]; !ok {
			change[k] = "" // POSIX pax: an empty value removes the record
		}
	}
	if err := t.w.WriteGlobal(change); err != nil {
		return err
	}
	t.globals = records
	return nil
}

func (z *zipWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	switch s := e.sys.(type) {
	case *zip.Entry:
		if err := z.setComment(e); err != nil {
			return true, refused(err)
		}
		c := *s
		was := zipEntry(&s.Header)
		if err := applyZip(&c.Header, e, was); err != nil {
			return true, refused(err)
		}
		relinked := false
		if e.Type == TypeSymlink {
			// The target is the content, so a new one is written anew.
			target, err := s.AppendContext(ctx, nil)
			if err != nil {
				return true, refused(err)
			}
			relinked = e.Linkname != string(target)
		}
		if relinked || z.encrypts && s.Flags&zip.FlagEncrypted == 0 && e.Type != TypeDir {
			return true, z.recompress(ctx, c.Header, e)
		}
		return true, refused(z.w.CopyContext(ctx, &c))
	case *zip.Header:
		if s.Flags&zip.FlagEncrypted != 0 && !z.encrypts {
			return true, refused(&UnsupportedError{Format: "zip", Entry: e.Name,
				Feature: "copying an encrypted entry from a stream without WithPassword"})
		}
		h := *s
		if err := applyZip(&h, e, zipEntry(s)); err != nil {
			return true, refused(err)
		}
		return true, z.recompress(ctx, h, e)
	}
	return false, nil
}

// setComment takes the comment of the first zip that entries are copied from.
func (z *zipWriter) setComment(e *Entry) error {
	if z.commented || e.from == nil || e.from.comment == "" {
		return nil
	}
	z.commented = true
	return z.w.SetComment(e.from.comment)
}

// Extra field IDs that hold times (APPNOTE 4.5.5, 4.6.1).
const (
	extraNTFS      = 0x000a
	extraTimestamp = 0x5455
)

func applyZip(h *zip.Header, e, was *Entry) error {
	if e.Name != was.Name {
		name := e.Name
		if e.Type == TypeDir && !strings.HasSuffix(name, "/") {
			name += "/"
		}
		h.Name, h.RawName = name, nil
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.SetMode(e.Mode)
	}
	if e.Modified.Equal(was.Modified) && e.Accessed.Equal(was.Accessed) {
		return nil
	}
	// The check byte of ZipCrypto with a data descriptor is the time of day
	// (APPNOTE 6.1.6).
	if h.Flags&(zip.FlagEncrypted|zip.FlagDataDescriptor) == zip.FlagEncrypted|zip.FlagDataDescriptor && h.Method != zip.AES {
		return &UnsupportedError{Format: "zip", Entry: e.Name, Feature: "changing the time of a ZipCrypto entry with a data descriptor"}
	}
	h.Modified, h.Accessed, h.Created = e.Modified, e.Accessed, time.Time{}
	h.DOSDate, h.DOSTime = dosTime(e.Modified)
	var extra []byte
	for x := h.Extra; len(x) >= 4; {
		n := min(4+int(binary.LittleEndian.Uint16(x[2:])), len(x))
		if id := binary.LittleEndian.Uint16(x); id != extraNTFS && id != extraTimestamp {
			extra = append(extra, x[:n]...)
		}
		x = x[n:]
	}
	if t := e.Modified.Unix(); !e.Modified.IsZero() && t == int64(int32(t)) {
		extra = binary.LittleEndian.AppendUint16(extra, extraTimestamp)
		extra = binary.LittleEndian.AppendUint16(extra, 5)
		extra = binary.LittleEndian.AppendUint32(append(extra, 1), uint32(t))
	}
	h.Extra = extra
	return nil
}

// dosTime gives the MS-DOS date and time of t in UTC (APPNOTE 4.4.6), within
// the years they reach.
func dosTime(t time.Time) (date, clock uint16) {
	t = t.UTC()
	switch {
	case t.Year() < 1980:
		return 1<<5 | 1, 0
	case t.Year() > 2107:
		return 127<<9 | 12<<5 | 31, 23<<11 | 59<<5 | 29
	}
	return uint16((t.Year()-1980)<<9 | int(t.Month())<<5 | t.Day()),
		uint16(t.Hour()<<11 | t.Minute()<<5 | t.Second()/2)
}

// recompress writes a zip entry anew with its method and metadata.
func (z *zipWriter) recompress(ctx context.Context, h zip.Header, e *Entry) error {
	h.Method, h.Flags, h.CRC32, h.CompressedSize, h.ReaderVersion = h.Compression(), 0, 0, 0, 0
	var r io.Reader = bytes.NewReader(nil)
	size := int64(0)
	switch e.Type {
	case TypeDir:
	case TypeSymlink:
		r, size = strings.NewReader(e.Linkname), int64(len(e.Linkname))
	default:
		rc, err := content(ctx, e)
		if err != nil {
			return err
		}
		defer rc.Close()
		r, size = rc, e.Size
	}
	return z.store(ctx, &h, r, size)
}

func (c *cpioWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*cpio.Entry)
	if !ok {
		return false, nil
	}
	h, was := s.Header, cpioEntry(s)
	if e.Name != was.Name {
		h.Name, h.RawName = e.Name, nil
	}
	// A name that was read as a hard link has no target of its own to change.
	if s.Type == cpio.TypeSymlink && e.Linkname != was.Linkname {
		h.Linkname, h.RawLinkname = e.Linkname, nil
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.UnixMode = unixMode(e, cpio.NoPermissions)
	}
	h.Modified, h.UID, h.GID = e.Modified, e.UID, e.GID
	h.DevMajor, h.DevMinor = e.DevMajor, e.DevMinor

	linked := h.Type == cpio.TypeReg && h.NLink > 1
	stub := false
	var key cpioLink
	if linked {
		key = cpioLink{e.from, cpioFile{h.FSMajor, h.FSMinor, h.Inode}}
		h.Inode = c.inode(key)
		// Outside odc, the content of a file is stored with one of its names.
		stub = c.format != cpio.FormatODC && (s.FromLaterLink || e.Type == TypeHardlink)
		if stub {
			h.Size = 0
		} else if c.format == cpio.FormatODC && e.Type == TypeHardlink {
			return true, refused(&UnsupportedError{Format: "cpio", Entry: e.Name,
				Feature: "copying a hard link read from a stream into an odc archive"})
		}
	}
	create := func() (io.WriteCloser, error) { return c.w.Create(&h) }
	if stub {
		if c.held != nil && c.held.key == key {
			c.held.stubs--
		} else if err := c.flush(); err != nil {
			return true, err
		}
		if err := transfer(ctx, e, 0, create); err != nil {
			return true, err
		}
		if _, done := c.complete[key]; !done {
			if c.missing == nil {
				c.missing = map[cpioLink]string{}
			}
			c.missing[key] = e.Name
		}
		if c.held != nil && c.held.stubs == 0 {
			return true, c.flush()
		}
		return true, nil
	}
	if err := c.flush(); err != nil {
		return true, err
	}
	if linked {
		if c.complete == nil {
			c.complete = map[cpioLink]struct{}{}
		}
		// The names that a stream gives after the content came before it.
		if e.links > 0 && c.format != cpio.FormatODC {
			var b bytes.Buffer
			rc, err := content(ctx, e)
			if err != nil {
				return true, err
			}
			defer rc.Close()
			if err := copyContent(ctx, &b, rc, h.Size); err != nil {
				return true, err
			}
			c.held = &heldLink{key: key, h: h, data: b.Bytes(), stubs: e.links}
			return true, nil
		}
	}
	err := transfer(ctx, e, h.Size, create)
	if err == nil && linked {
		c.complete[key] = struct{}{}
		delete(c.missing, key)
	}
	return true, err
}

// inode returns the number to store for a hard-linked file, which is the one it
// had unless a file of another archive has taken it.
func (c *cpioWriter) inode(key cpioLink) int64 {
	if n, ok := c.inodes[key]; ok {
		return n
	}
	if c.inodes == nil {
		c.inodes, c.taken = map[cpioLink]int64{}, map[cpioFile]bool{}
	}
	f := key.file
	// Spare numbers come from the top of what an odc header holds.
	for spare := int64(1<<18 - 1); c.taken[f]; spare-- {
		f.inode = spare
	}
	c.taken[f] = true
	c.inodes[key] = f.inode
	return f.inode
}

// flush writes the content that waited for the other names of its file.
func (c *cpioWriter) flush() error {
	p := c.held
	if p == nil {
		return nil
	}
	c.held = nil
	if err := c.w.Add(&p.h, p.data); err != nil {
		return err
	}
	c.complete[p.key] = struct{}{}
	delete(c.missing, p.key)
	return nil
}

func (z *sevenZipWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*sevenzip.Entry)
	if !ok {
		return false, nil
	}
	if e.encrypted && !z.encrypts {
		return true, refused(&UnsupportedError{Format: "7z", Entry: e.Name,
			Feature: "copying an encrypted entry without WithPassword"})
	}
	h, was := s.Header, sevenZipEntry(s)
	if e.Name != was.Name {
		h.Name, h.RawName = renamed(h.Name, e.Name), nil
	}
	if e.Linkname != was.Linkname {
		h.Linkname = e.Linkname
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.UnixMode, h.HasMode, h.HasAttributes = uint32(unixMode(e, 0)), true, false
	}
	h.Modified, h.Accessed = e.Modified, e.Accessed
	switch h.Type {
	case sevenzip.TypeDir:
		return true, refused(z.w.AddContext(ctx, &h, nil))
	case sevenzip.TypeSymlink:
		// The target is the content.
		h.Size = int64(len(h.Linkname))
		w, err := z.w.Create(&h)
		if err != nil {
			return true, refused(err)
		}
		if _, err := io.WriteString(w, h.Linkname); err != nil {
			return true, err
		}
		return true, w.Close()
	}
	return true, transfer(ctx, e, h.Size, func() (io.WriteCloser, error) { return z.w.Create(&h) })
}

func (i *isoWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*iso9660.Entry)
	if !ok {
		return false, nil
	}
	if err := i.setVolume(e); err != nil {
		return true, refused(err)
	}
	h, was := s.Header, isoEntry(s)
	h.Name = strings.TrimRight(h.Name, "/")
	if e.Name != was.Name {
		h.Name, h.RawName = strings.TrimRight(e.Name, "/"), nil
	}
	if e.Linkname != was.Linkname {
		h.Linkname, h.RawLinkname = e.Linkname, nil
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.UnixMode = unixMode(e, iso9660.NoPermissions)
	}
	h.Modified, h.Accessed, h.Changed = e.Modified, e.Accessed, e.Changed
	h.UID, h.GID, h.DevMajor, h.DevMinor = e.UID, e.GID, e.DevMajor, e.DevMinor

	// Names of one file share the content, and the serial number where one is
	// recorded (RRIP 4.1.1).
	var key isoFile
	if rr := s.RockRidge; rr != nil && rr.Links > 1 && h.Type == iso9660.TypeReg && (rr.Serial != 0 || h.Size > 0) {
		key = isoFile{e.from, rr.Serial, s.ExtentLocation, h.Size}
		if first, ok := i.links[key]; ok {
			h.Type, h.Linkname, h.RawLinkname, h.Size = iso9660.TypeLink, first, nil, 0
		}
	}
	size := int64(0)
	if h.Type == iso9660.TypeReg {
		size = h.Size
	}
	err := transfer(ctx, e, size, func() (io.WriteCloser, error) { return i.w.Create(&h) })
	if err == nil && key.from != nil && h.Type == iso9660.TypeReg {
		if i.links == nil {
			i.links = map[isoFile]string{}
		}
		i.links[key] = h.Name
	}
	return true, err
}

// setVolume takes the volume of the first image that entries are copied from,
// unless the options describe one.
func (i *isoWriter) setVolume(e *Entry) error {
	if i.volumeSet || e.from == nil || e.from.volume == nil {
		return nil
	}
	i.volumeSet = true
	v := i.w.Volume()
	if v.VolumeID != "CDROM" || v.VolumeSetID+v.SystemID+v.PublisherID+v.PreparerID+v.ApplicationID != "" ||
		!v.Created.IsZero() || !v.Modified.IsZero() {
		return nil
	}
	return i.w.SetVolume(*e.from.volume)
}

func (a arWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*ar.Entry)
	if !ok {
		return false, nil
	}
	h, was := s.Header, arEntry(s)
	if e.Name != was.Name {
		h.Name, h.RawName = e.Name, nil
	}
	if e.Mode != was.Mode || e.HasMode != was.HasMode {
		h.UnixMode = unixMode(e, ar.NoPermissions)
	}
	h.Modified, h.UID, h.GID = e.Modified, e.UID, e.GID
	return true, transfer(ctx, e, h.Size, func() (io.WriteCloser, error) { return a.w.Create(&h) })
}

// cfbPlace is where an entry of a compound file is.
type cfbPlace struct {
	up   *cfbPlace // nil in the root
	name string    // the stored name of the entry itself
	path string    // the Entry's Name as read
}

// names returns the stored names from the root to p.
func (p *cfbPlace) names() []string {
	var names []string
	for ; p != nil; p = p.up {
		names = append(names, p.name)
	}
	slices.Reverse(names)
	return names
}

func (c *cfbWriter) copy(ctx context.Context, e *Entry) (bool, error) {
	s, ok := e.sys.(*cfb.Entry)
	if !ok || e.cfb == nil {
		return false, nil
	}
	if !c.rooted && e.from != nil && e.from.root != nil {
		m := e.from.root.Metadata()
		m.Created, m.CreatedFileTime = time.Time{}, 0 // the root records none
		if err := c.w.Root().SetMetadata(m); err != nil {
			return true, refused(err)
		}
		c.rooted = true
	}
	names := e.cfb.names()
	if e.Name != e.cfb.path {
		names = strings.Split(strings.TrimRight(e.Name, "/"), "/")
	}
	last := len(names) - 1
	parent, err := c.w.Root().At(names[:last]...)
	if err != nil {
		return true, refused(err)
	}
	if s.IsDir() {
		m := s.Metadata()
		if !e.Modified.Equal(s.Modified) {
			m.Modified, m.ModifiedFileTime = e.Modified, 0
		}
		_, err = parent.CreateStorage(names[last], m)
		return true, refused(err)
	}
	if s.StateBits != 0 {
		return true, refused(&UnsupportedError{Format: "cfb", Entry: e.Name, Feature: "copying a stream with state bits"})
	}
	rc, err := content(ctx, e)
	if err != nil {
		return true, err
	}
	defer rc.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(contextReader{ctx, rc}); err != nil {
		return true, err
	}
	return true, refused(parent.Add(names[last], b.Bytes()))
}
