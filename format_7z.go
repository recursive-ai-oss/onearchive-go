package onearchive

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/sevenzip"
)

func init() {
	registerContainer(&container{
		format: FormatSevenZip, extensions: []string{".7z"}, peek: 6,
		match: func(head []byte) int {
			if len(head) >= 6 && string(head[:6]) == "7z\xbc\xaf\x27\x1c" {
				return sureMatch
			}
			return noMatch
		},
		open:  openSevenZip,
		write: []string{".7z"}, create: createSevenZip,
	})
}

type (
	sevenZipReaderOptions []sevenzip.ReaderOption
	sevenZipWriterOptions []sevenzip.WriterOption
)

// WithSevenZipReaderOptions passes options to the 7z reader, after those made
// from this package's. They take effect at opening.
func WithSevenZipReaderOptions(opts ...sevenzip.ReaderOption) Option {
	return readOption(func(c *config) { c.sevenZip = append(c.sevenZip, opts...) })
}

// WithSevenZipWriterOptions passes options to the 7z writer, such as
// sevenzip.WithMethod. They come after those made from this package's; other
// formats ignore them.
func WithSevenZipWriterOptions(opts ...sevenzip.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.sevenZip = append(c.sevenZip, opts...) })
}

// openSevenZip lists an archive. Its header is at its end, so a stream is held
// in memory, up to MaxTotalSize. Anti-items, which mark deletions in an update
// archive, are left out: nothing is ever deleted because of one.
func openSevenZip(ctx context.Context, in input) (entryReader, error) {
	if err := hold(ctx, &in, "7z"); err != nil {
		return nil, err
	}
	opts := append([]sevenzip.ReaderOption{sevenzip.WithLimits(in.cfg.limits)}, in.cfg.sevenZip...)
	if in.cfg.password != "" {
		opts = append(opts, sevenzip.WithPassword(in.cfg.password))
	}
	r, err := sevenzip.NewReaderContext(ctx, in.ra, in.size, opts...)
	if err != nil {
		return nil, err
	}
	var list listed
	folders := r.Folders()
	for h, err := range r.Entries() {
		if err != nil {
			return nil, err
		}
		if !h.Anti {
			e := sevenZipEntry(h)
			e.encrypted = !h.EmptyStream && h.Folder >= 0 && h.Folder < len(folders) &&
				slices.ContainsFunc(folders[h.Folder].Coders, func(c sevenzip.Coder) bool { return c.Method == sevenzip.AES })
			list = append(list, e)
		}
	}
	return &list, nil
}

func sevenZipEntry(h *sevenzip.Entry) *Entry {
	e := &Entry{
		Name: h.Name, Linkname: h.Linkname, Size: h.Size, Mode: h.Mode(), HasMode: h.HasMode,
		Modified: h.Modified, Accessed: h.Accessed,
		open: h.OpenContext, sys: h,
	}
	switch h.Type {
	case sevenzip.TypeDir:
		e.Type = TypeDir
		e.Name = strings.TrimRight(e.Name, "/")
	case sevenzip.TypeSymlink:
		e.Type = TypeSymlink
	case sevenzip.TypeChar:
		e.Type = TypeCharDevice
	case sevenzip.TypeBlock:
		e.Type = TypeBlockDevice
	case sevenzip.TypeFifo:
		e.Type = TypeFifo
	case sevenzip.TypeSocket:
		e.Type = TypeSocket
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e
}

func createSevenZip(w io.Writer, c *createConfig) (entryWriter, error) {
	var opts []sevenzip.WriterOption
	if c.level != nil {
		opts = append(opts, sevenzip.WithLevel(*c.level))
	}
	opts = append(opts, c.sevenZip...)
	if c.password != "" {
		opts = append(opts, sevenzip.WithEncryption(c.password))
	}
	return &sevenZipWriter{w: sevenzip.NewWriter(w, opts...), encrypts: c.password != ""}, nil
}

type sevenZipWriter struct {
	w        *sevenzip.Writer
	encrypts bool
}

func (z *sevenZipWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	h := &sevenzip.Header{Name: e.Name, Linkname: e.Linkname, Modified: e.Modified, Accessed: e.Accessed, HasMode: true}
	if h.Modified.IsZero() {
		h.Modified = time.Unix(0, 0)
	}
	def := fs.FileMode(0o644)
	switch e.Type {
	case TypeFile:
	case TypeDir:
		h.Type, def = sevenzip.TypeDir, 0o755
	case TypeSymlink:
		// The target is the content.
		h.Type, def = sevenzip.TypeSymlink, 0o777
		r, size = strings.NewReader(e.Linkname), int64(len(e.Linkname))
	default:
		return refused(unwritable("a " + e.Type.String() + " in a 7z"))
	}
	mode := *e
	if mode.Mode.Perm() == 0 && !e.HasMode {
		mode.Mode |= def
	}
	// A stored mode without any bits is written as such.
	h.UnixMode = uint32(unixMode(&mode, 0))
	if e.Type == TypeDir {
		return refused(z.w.AddContext(ctx, h, nil))
	}
	var err error
	if r, h.Size, err = sized(r, size); err != nil {
		return err
	}
	w, err := z.w.Create(h)
	if err != nil {
		return refused(err)
	}
	if err := copyContent(ctx, w, r, h.Size); err != nil {
		return err
	}
	return w.Close()
}

func (z *sevenZipWriter) close(ctx context.Context) error { return z.w.CloseContext(ctx) }
