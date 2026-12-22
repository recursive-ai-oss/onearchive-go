package onearchive

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"recursiveai.org/go/onearchive/cpio"
)

func init() {
	registerContainer(&container{
		format: FormatCpio, extensions: []string{".cpio"}, peek: 110,
		write: []string{".cpio"}, create: createCpio,
		match: matchCpio,
		open: func(_ context.Context, in input) (entryReader, error) {
			src := in.stream()
			_, seekable := src.(io.Seeker)
			return &cpioEntries{r: cpio.NewReader(src, append([]cpio.ReaderOption{cpio.WithLimits(in.cfg.limits)}, in.cfg.cpio...)...), src: src,
				compressed: in.cfg.compressed, forward: !seekable}, nil
		},
	})
}

// matchCpio is sure of a magic number that is followed by the digits of a
// header: six characters alone could start the name of a tar's first entry.
func matchCpio(head []byte) int {
	if len(head) < 6 {
		return noMatch
	}
	var end int
	var digits string
	switch string(head[:6]) {
	case "070701", "070702":
		end, digits = 110, "0123456789abcdefABCDEF"
	case "070707":
		end, digits = 76, "01234567"
	default:
		return noMatch
	}
	for _, c := range head[6:min(end, len(head))] {
		if strings.IndexByte(digits, c) < 0 {
			return noMatch
		}
	}
	if len(head) < end {
		return likelyMatch
	}
	return sureMatch
}

type cpioEntries struct {
	r          *cpio.Reader
	src        io.Reader
	compressed bool

	// A newc archive stores the content of a file with several names only with
	// the last. An input that cannot be read at any offset cannot give it to
	// the earlier ones, so they wait and follow that entry as hard links to it.
	forward bool
	waiting map[cpioFile][]*Entry
	order   []cpioFile // the keys of waiting, in archive order
	ready   []*Entry
	done    bool
}

type cpioFile struct{ major, minor, inode int64 }

func (c *cpioEntries) next(ctx context.Context) (*Entry, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(c.ready) > 0 {
			e := c.ready[0]
			c.ready = c.ready[1:]
			return e, nil
		}
		if c.done {
			return nil, io.EOF
		}
		h, err := c.r.NextContext(ctx)
		if err == io.EOF {
			if c.compressed {
				// As for a tar: the checksum and length of the stream are checked.
				if derr := drain(ctx, c.src); derr != nil {
					return nil, derr
				}
			}
			// Names whose content never came are empty files.
			c.done = true
			for _, k := range c.order {
				c.ready = append(c.ready, c.waiting[k]...)
				delete(c.waiting, k)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		e := cpioEntry(h)
		if !c.forward || h.Type != cpio.TypeReg {
			return e, nil
		}
		k := cpioFile{h.FSMajor, h.FSMinor, h.Inode}
		if h.LinkStub {
			if c.waiting == nil {
				c.waiting = map[cpioFile][]*Entry{}
			}
			if _, ok := c.waiting[k]; !ok {
				c.order = append(c.order, k)
			}
			c.waiting[k] = append(c.waiting[k], e)
			continue
		}
		if h.NLink > 1 {
			e.links = len(c.waiting[k])
			for _, w := range c.waiting[k] {
				w.Type, w.Linkname = TypeHardlink, e.Name
				c.ready = append(c.ready, w)
			}
			delete(c.waiting, k)
		}
		return e, nil
	}
}

func cpioEntry(h *cpio.Entry) *Entry {
	e := &Entry{
		Name: h.Name, Linkname: h.Linkname, Size: h.Size, Mode: h.FileMode(), HasMode: h.UnixMode != cpio.NoPermissions,
		Modified: h.Modified, UID: h.UID, GID: h.GID, DevMajor: h.DevMajor, DevMinor: h.DevMinor,
		open: h.OpenContext, sys: h,
	}
	switch h.Type {
	case cpio.TypeDir:
		e.Type = TypeDir
		if n := strings.TrimRight(e.Name, "/"); n != "" {
			e.Name = n
		}
	case cpio.TypeSymlink:
		e.Type = TypeSymlink
	case cpio.TypeChar:
		e.Type = TypeCharDevice
	case cpio.TypeBlock:
		e.Type = TypeBlockDevice
	case cpio.TypeFifo:
		e.Type = TypeFifo
	case cpio.TypeSocket:
		e.Type = TypeSocket
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e
}

// placeholderMode gives an entry without stored permissions the usual ones.
func placeholderMode(m fs.FileMode) fs.FileMode {
	if m.IsDir() {
		return m.Type() | 0o755
	}
	return m.Type() | 0o644
}

type (
	cpioReaderOptions []cpio.ReaderOption
	cpioWriterOptions []cpio.WriterOption
)

// WithCpioReaderOptions passes options to the cpio reader, after those made
// from this package's. They take effect at opening.
func WithCpioReaderOptions(opts ...cpio.ReaderOption) Option {
	return readOption(func(c *config) { c.cpio = append(c.cpio, opts...) })
}

// WithCpioWriterOptions passes options to the cpio writer. Other formats
// ignore them.
func WithCpioWriterOptions(opts ...cpio.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.cpio = append(c.cpio, opts...) })
}

func createCpio(w io.Writer, c *createConfig) (entryWriter, error) {
	z := cpio.NewWriter(w, c.cpio...)
	return &cpioWriter{w: z, format: z.Format()}, nil
}

type cpioWriter struct {
	w      *cpio.Writer
	format cpio.Format

	// Of the hard-linked files that Writer.Copy writes: the numbers given to
	// them, those whose content is stored and those that still lack it.
	inodes   map[cpioLink]int64
	taken    map[cpioFile]bool
	complete map[cpioLink]struct{}
	missing  map[cpioLink]string // a name that was stored without content
	held     *heldLink
}

// cpioLink is a hard-linked file of one archive.
type cpioLink struct {
	from *Archive
	file cpioFile
}

// heldLink is the content of a file, which is written after the names of it
// that are still to be copied.
type heldLink struct {
	key   cpioLink
	h     cpio.Header
	data  []byte
	stubs int
}

var cpioTypes = map[EntryType]cpio.Type{
	TypeFile: cpio.TypeReg, TypeDir: cpio.TypeDir, TypeSymlink: cpio.TypeSymlink,
	TypeCharDevice: cpio.TypeChar, TypeBlockDevice: cpio.TypeBlock, TypeFifo: cpio.TypeFifo,
}

func (c *cpioWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	if err := c.flush(); err != nil {
		return err
	}
	typ, ok := cpioTypes[e.Type]
	if !ok {
		return refused(unwritable("a " + e.Type.String() + " in a cpio archive"))
	}
	h := &cpio.Header{
		Name: e.Name, Linkname: e.Linkname, Type: typ, UnixMode: unixMode(e, cpio.NoPermissions),
		UID: e.UID, GID: e.GID, Modified: e.Modified, DevMajor: e.DevMajor, DevMinor: e.DevMinor,
	}
	if e.Type == TypeFile {
		var err error
		if r, h.Size, err = sized(r, size); err != nil {
			return err
		}
	}
	w, err := c.w.Create(h)
	if err != nil {
		return refused(err)
	}
	if e.Type == TypeFile {
		if err := copyContent(ctx, w, r, h.Size); err != nil {
			return err
		}
	}
	return w.Close()
}

func (c *cpioWriter) close(ctx context.Context) error {
	if err := c.flush(); err != nil {
		return err
	}
	if len(c.missing) > 0 {
		return &UnsupportedError{Format: "cpio", Entry: slices.Min(slices.Collect(maps.Values(c.missing))),
			Feature: "copying a hard link without the name that holds the content"}
	}
	return c.w.CloseContext(ctx)
}
