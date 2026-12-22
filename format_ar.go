package onearchive

import (
	"context"
	"io"

	"recursiveai.org/go/onearchive/ar"
)

func init() {
	registerContainer(&container{
		format: FormatAr, extensions: []string{".ar", ".a", ".deb"}, peek: 8,
		write: []string{".ar", ".a"}, create: createAr,
		match: func(head []byte) int {
			if len(head) >= 8 && (string(head[:8]) == "!<arch>\n" || string(head[:8]) == "!<thin>\n") {
				return sureMatch
			}
			return noMatch
		},
		open: func(_ context.Context, in input) (entryReader, error) {
			return &arEntries{r: ar.NewReader(in.stream(), append([]ar.ReaderOption{ar.WithLimits(in.cfg.limits)}, in.cfg.ar...)...)}, nil
		},
	})
}

type arEntries struct{ r *ar.Reader }

func (a *arEntries) next(ctx context.Context) (*Entry, error) {
	h, err := a.r.NextContext(ctx)
	if err != nil {
		return nil, err
	}
	return arEntry(h), nil
}

func arEntry(h *ar.Entry) *Entry {
	e := &Entry{
		Name: h.Name, Size: h.Size, Mode: h.FileMode(), HasMode: h.UnixMode != ar.NoPermissions,
		Modified: h.Modified, UID: h.UID, GID: h.GID,
		open: h.OpenContext, sys: h,
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e
}

type (
	arReaderOptions []ar.ReaderOption
	arWriterOptions []ar.WriterOption
)

// WithArReaderOptions passes options to the ar reader, after those made from
// this package's. They take effect at opening.
func WithArReaderOptions(opts ...ar.ReaderOption) Option {
	return openOption(func(c *config) { c.ar = append(c.ar, opts...) })
}

// WithArWriterOptions passes options to the ar writer. Other formats ignore
// them.
func WithArWriterOptions(opts ...ar.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.ar = append(c.ar, opts...) })
}

func createAr(w io.Writer, c *createConfig) (entryWriter, error) {
	return arWriter{ar.NewWriter(w, c.ar...)}, nil
}

type arWriter struct{ w *ar.Writer }

func (a arWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	if e.Type != TypeFile {
		return refused(unwritable("a " + e.Type.String() + " in an ar archive"))
	}
	h := &ar.Header{Name: e.Name, UnixMode: unixMode(e, ar.NoPermissions), UID: e.UID, GID: e.GID, Modified: e.Modified}
	var err error
	if r, h.Size, err = sized(r, size); err != nil {
		return err
	}
	w, err := a.w.Create(h)
	if err != nil {
		return refused(err)
	}
	if err := copyContent(ctx, w, r, h.Size); err != nil {
		return err
	}
	return w.Close()
}

func (a arWriter) close(ctx context.Context) error { return a.w.CloseContext(ctx) }
