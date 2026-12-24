package onearchive

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/zip"
)

func init() {
	registerContainer(&container{
		format: FormatZip, extensions: []string{".zip"}, peek: 4,
		write: []string{".zip"}, create: createZip,
		match: func(head []byte) int {
			if len(head) >= 4 {
				switch string(head[:4]) {
				case "PK\x03\x04", "PK\x05\x06", "PK\x07\x08", "PK00":
					return sureMatch
				}
			}
			return noMatch
		},
		open: openZip,
	})
}

func openZip(ctx context.Context, in input) (entryReader, error) {
	opts := []zip.ReaderOption{zip.WithLimits(in.cfg.limits)}
	if in.cfg.recovery {
		opts = append(opts, zip.WithRecovery())
	}
	opts = append(opts, in.cfg.zip...)
	if in.cfg.password != "" {
		opts = append(opts, zip.WithPassword(in.cfg.password))
	}
	if in.ra == nil {
		return &zipStream{r: zip.NewStreamReader(in.r, opts...), limits: in.cfg.limits}, nil
	}
	r := in.zip
	if r == nil {
		var err error
		if r, err = zip.NewReaderContext(ctx, in.ra, in.size, opts...); err != nil {
			return nil, err
		}
	}
	z := &zipEntries{r: r, limits: in.cfg.limits, recovery: in.cfg.recovery, comment: string(r.RawComment())}
	// What recovery found damaged on opening, by the offset of the local header.
	damaged := map[int64]bool{}
	for _, d := range r.Damage() {
		if d.Name != "" {
			damaged[d.Offset] = true
		}
	}
	for e, err := range r.Entries() {
		if err != nil {
			return nil, err
		}
		z.rest = append(z.rest, e)
		z.damaged = append(z.damaged, damaged[e.Offset])
	}
	return z, nil
}

// zipEntries reads a zip through its central directory.
type zipEntries struct {
	r        *zip.Reader
	limits   Limits
	recovery bool
	rest     []*zip.Entry
	damaged  []bool // as rest
	comment  string
}

func (z *zipEntries) adopt(a *Archive) {
	a.comment = z.comment
	a.zip, a.zipLimits = z.r, z.limits
}

func (z *zipEntries) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(z.rest) == 0 {
		return nil, io.EOF
	}
	h := z.rest[0]
	z.rest = z.rest[1:]
	e := zipEntry(&h.Header)
	e.Damaged, z.damaged = z.damaged[0], z.damaged[1:]
	e.open, e.sys = h.OpenContext, h
	if e.Type == TypeSymlink {
		// The target is the entry's content.
		if err := core.CheckNameLength(z.limits, "zip", int(min(h.Size, 1<<30))); err != nil {
			return nil, err
		}
		target, err := h.AppendContext(ctx, nil)
		if err != nil {
			// Recovery goes on to the next entry; this link has no target.
			if !z.recovery || !isDamage(err) {
				return nil, err
			}
			e.Damaged = true
		}
		e.Linkname, e.Size = string(target), 0
	}
	return e, nil
}

func zipEntry(h *zip.Header) *Entry {
	mode := h.Mode()
	host := h.CreatorVersion >> 8
	e := &Entry{
		Name: h.Name, Size: h.Size, Mode: mode, Modified: h.Modified, Accessed: h.Accessed,
		// Only Unix and OS X hosts (APPNOTE 4.4.2) record permissions.
		HasMode: (host == 3 || host == 19) && h.ExternalAttrs>>16 != 0,
	}
	switch {
	case mode.IsDir():
		e.Type = TypeDir
		e.Size = 0
		if n := strings.TrimRight(e.Name, `/\`); n != "" {
			e.Name = n
		}
	case mode&fs.ModeSymlink != 0:
		e.Type = TypeSymlink
	case mode&fs.ModeCharDevice != 0:
		e.Type = TypeCharDevice
	case mode&fs.ModeDevice != 0:
		e.Type = TypeBlockDevice
	case mode&fs.ModeNamedPipe != 0:
		e.Type = TypeFifo
	case mode&fs.ModeSocket != 0:
		e.Type = TypeSocket
	}
	return e
}

// zipStream reads a zip forward through its local headers, which record neither
// permissions nor links.
type zipStream struct {
	r      *zip.StreamReader
	limits Limits
	n      int // entries returned
}

func (z *zipStream) next(ctx context.Context) (*Entry, error) {
	h, err := z.r.NextContext(ctx)
	if err != nil {
		z.n++ // the reader has left the last entry
		return nil, err
	}
	z.n++
	e := zipEntry(h)
	if h.Flags&zip.FlagDataDescriptor != 0 {
		e.Size = -1
	}
	n, opened := z.n, false
	e.sys = h
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		if z.n != n || opened {
			return nil, streamedPast("zip", e.Name)
		}
		opened = true
		return core.ReadCloser(contextReader{ctx, z.r}), nil
	}
	return e, nil
}

type (
	zipReaderOptions []zip.ReaderOption
	zipWriterOptions []zip.WriterOption
)

// WithZipReaderOptions passes options to the zip reader, after those made from
// this package's, such as zip.WithPassword. They take effect at opening.
func WithZipReaderOptions(opts ...zip.ReaderOption) Option {
	return openOption(func(c *config) { c.zip = append(c.zip, opts...) })
}

// WithZipWriterOptions passes options to the zip writer, after those made from
// this package's. Other formats ignore them.
func WithZipWriterOptions(opts ...zip.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.zip = append(c.zip, opts...) })
}

func createZip(w io.Writer, c *createConfig) (entryWriter, error) {
	var opts []zip.WriterOption
	method := zip.Deflate
	store := c.level != nil && *c.level == 0 && c.method == nil
	if c.method != nil {
		method = *c.method
		if !slices.Contains(zipMethods, method) {
			return nil, core.Invalid(unwritable("zip entries with method " + strconv.Itoa(int(method))))
		}
	} else if store {
		method = zip.Store
	}
	if c.level != nil && !store {
		opts = append(opts, zip.WithLevel(*c.level))
	}
	opts = append(opts, c.zip...)
	if c.password != "" {
		opts = append(opts, zip.WithEncryption(zip.AES256, c.password))
	}
	z := zip.NewWriter(w, opts...)
	if c.comment != "" {
		if err := z.SetComment(c.comment); err != nil {
			return nil, err
		}
	}
	return &zipWriter{w: z, method: method, encrypts: c.password != "", commented: c.comment != ""}, nil
}

// The methods that the zip writer compresses with.
var zipMethods = []zip.Method{zip.Store, zip.Deflate, zip.Deflate64, zip.BZip2, zip.LZMA, zip.Zstd, zip.XZ, zip.PPMd}

// WithZipMethod sets the compression method of the files of a zip; directories
// and symbolic links are always stored. The default is zip.Deflate, or
// zip.Store with WithLevel(0). With a method given, WithLevel is on the scale
// of that method (see zip.WithLevel). Other formats ignore it. Writer.Copy of
// a zip entry keeps the entry's own method.
func WithZipMethod(m zip.Method) CreateOption {
	return createOption(func(c *createConfig) { c.method = &m })
}

type zipWriter struct {
	w         *zip.Writer
	method    zip.Method // of the files that are added
	encrypts  bool
	commented bool
}

// maxWholeEntry is the largest entry that is read into memory, so that it needs
// no data descriptor.
const maxWholeEntry = 4 << 20

func (z *zipWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	h := &zip.Header{Name: e.Name, Modified: e.Modified}
	mode := e.Mode & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	def := fs.FileMode(0o644)
	switch e.Type {
	case TypeFile:
		h.Method = z.method
	case TypeDir:
		def = 0o755
		h.Name = strings.TrimRight(h.Name, "/") + "/"
	case TypeSymlink:
		// The target is the content.
		def = 0o777
		r, size = strings.NewReader(e.Linkname), int64(len(e.Linkname))
	default:
		return reject(unwritable("a " + e.Type.String() + " in a zip"))
	}
	if mode.Perm() == 0 && !e.HasMode {
		mode |= def
	}
	switch e.Type {
	case TypeDir:
		mode |= fs.ModeDir
	case TypeSymlink:
		mode |= fs.ModeSymlink
	}
	h.SetMode(mode)
	return z.store(ctx, h, r, size)
}

// store writes an entry with its content, whole if it is small enough to need
// no data descriptor.
func (z *zipWriter) store(ctx context.Context, h *zip.Header, r io.Reader, size int64) error {
	if size >= 0 && size <= maxWholeEntry {
		b := bytes.NewBuffer(make([]byte, 0, size))
		if err := copyContent(ctx, b, r, size); err != nil {
			return err
		}
		return refused(z.w.AddContext(ctx, h, b.Bytes()))
	}
	h.Size = max(size, 0)
	w, err := z.w.Create(h)
	if err != nil {
		return refused(err)
	}
	if err := copyContent(ctx, w, r, size); err != nil {
		return err
	}
	return w.Close()
}

func (z *zipWriter) close(context.Context) error { return z.w.Close() }
