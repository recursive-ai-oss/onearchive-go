package onearchive

import (
	"context"
	"io"
	"maps"
	"strings"

	"recursiveai.org/go/onearchive/tar"
)

func init() {
	registerContainer(&container{
		format: FormatTar, extensions: []string{".tar"}, peek: 512,
		write: []string{".tar"}, create: createTar,
		match: func(head []byte) int {
			switch {
			case !tar.ProbeBlock(head):
				return noMatch
			case string(head[257:262]) == "ustar":
				return sureMatch
			}
			return likelyMatch // V7 has no magic
		},
		open: func(_ context.Context, in input) (entryReader, error) {
			src := in.stream()
			return &tarEntries{r: tar.NewReader(src, append([]tar.ReaderOption{tar.WithLimits(in.cfg.limits)}, in.cfg.tar...)...), src: src, compressed: in.cfg.compressed}, nil
		},
	})
}

type tarEntries struct {
	r          *tar.Reader
	src        io.Reader
	compressed bool
	globals    map[string]string
}

func (t *tarEntries) next(ctx context.Context) (*Entry, error) {
	h, err := t.r.NextContext(ctx)
	if err == io.EOF && t.compressed {
		// The rest of the stream is read so that its checksum and length are
		// checked.
		if derr := drain(ctx, t.src); derr != nil {
			return nil, derr
		}
	}
	if err != nil {
		return nil, err
	}
	e := tarEntry(h)
	// The pax global records in force are kept for Writer.Copy, and shared by
	// the entries they are the same for.
	if g := t.r.GlobalRecords(); len(g) == 0 {
		t.globals = nil
	} else if !maps.Equal(g, t.globals) {
		t.globals = g
	}
	e.globals = t.globals
	return e, nil
}

func tarEntry(h *tar.Entry) *Entry {
	e := &Entry{
		Name: h.Name, Linkname: h.Linkname, Size: h.Size, Mode: h.Mode(), HasMode: true,
		Modified: h.Modified, Accessed: h.Accessed, Changed: h.Changed,
		UID: h.UID, GID: h.GID, Uname: h.Uname, Gname: h.Gname, DevMajor: h.DevMajor, DevMinor: h.DevMinor,
		open: h.OpenContext, sys: h,
	}
	switch {
	case h.IsDir():
		e.Type = TypeDir
	case h.Type == tar.TypeSymlink:
		e.Type = TypeSymlink
	case h.Type == tar.TypeLink:
		e.Type = TypeHardlink
	case h.Type == tar.TypeChar:
		e.Type = TypeCharDevice
	case h.Type == tar.TypeBlock:
		e.Type = TypeBlockDevice
	case h.Type == tar.TypeFifo:
		e.Type = TypeFifo
	}
	if e.Type == TypeDir {
		if n := strings.TrimRight(e.Name, "/"); n != "" {
			e.Name = n
		}
	}
	if h.Sparse != tar.NotSparse {
		for _, g := range h.SparseRegions {
			e.data = append(e.data, region{g.Offset, g.Length})
		}
		e.sparse = true
	}
	return e
}

type (
	tarReaderOptions []tar.ReaderOption
	tarWriterOptions []tar.WriterOption
)

// WithTarReaderOptions passes options to the tar reader, after those made from
// this package's. They take effect at opening.
func WithTarReaderOptions(opts ...tar.ReaderOption) Option {
	return openOption(func(c *config) { c.tar = append(c.tar, opts...) })
}

// WithTarWriterOptions passes options to the tar writer. Other formats ignore
// them.
func WithTarWriterOptions(opts ...tar.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.tar = append(c.tar, opts...) })
}

func createTar(w io.Writer, c *createConfig) (entryWriter, error) {
	return &tarWriter{w: tar.NewWriter(w, c.tar...)}, nil
}

type tarWriter struct {
	w       *tar.Writer
	globals map[string]string // in force, set by Writer.Copy
}

var tarTypes = map[EntryType]tar.Type{
	TypeFile: tar.TypeReg, TypeDir: tar.TypeDir, TypeSymlink: tar.TypeSymlink, TypeHardlink: tar.TypeLink,
	TypeCharDevice: tar.TypeChar, TypeBlockDevice: tar.TypeBlock, TypeFifo: tar.TypeFifo,
}

func (t *tarWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	typ, ok := tarTypes[e.Type]
	if !ok {
		return refused(unwritable("a " + e.Type.String() + " in a tar"))
	}
	h := &tar.Header{
		Name: e.Name, Linkname: e.Linkname, Type: typ, UnixMode: unixMode(e, tar.NoPermissions),
		UID: e.UID, GID: e.GID, Uname: e.Uname, Gname: e.Gname,
		Modified: e.Modified, Accessed: e.Accessed, Changed: e.Changed, DevMajor: e.DevMajor, DevMinor: e.DevMinor,
	}
	if e.Type == TypeFile {
		var err error
		if r, h.Size, err = sized(r, size); err != nil {
			return err
		}
	}
	w, err := t.w.Create(h)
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

func (t *tarWriter) close(context.Context) error { return t.w.Close() }
