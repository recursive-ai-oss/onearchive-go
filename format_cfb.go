package onearchive

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"math"
	"strings"

	"recursiveai.org/go/onearchive/cfb"
)

func init() {
	registerContainer(&container{
		format: FormatCFB, extensions: []string{".cfb", ".doc", ".xls", ".ppt", ".msg", ".msi"}, peek: 8,
		write: []string{".cfb"}, create: createCFB,
		match: func(head []byte) int {
			if len(head) >= 8 && string(head[:8]) == "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1" {
				return sureMatch
			}
			return noMatch
		},
		open: func(ctx context.Context, in input) (entryReader, error) {
			if in.ra == nil {
				if err := hold(ctx, &in); err != nil {
					return nil, err
				}
			}
			opts := []cfb.ReaderOption{cfb.WithLimits(in.cfg.limits)}
			if in.cfg.recovery {
				opts = append(opts, cfb.WithRecovery())
			}
			r, err := cfb.NewReaderContext(ctx, in.ra, in.size, opts...)
			if err != nil {
				return nil, err
			}
			c := &cfbEntries{}
			for name, s := range r.Root().All() {
				c.rest = append(c.rest, named{name, s})
			}
			return c, nil
		},
	})
}

type cfbEntries struct{ rest []named }

type named struct {
	path  string
	entry *cfb.Entry
}

func (c *cfbEntries) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(c.rest) == 0 {
		return nil, io.EOF
	}
	name, s := c.rest[0].path, c.rest[0].entry
	c.rest = c.rest[1:]
	e := &Entry{Name: name, Size: s.Size, Mode: 0o644, Modified: s.Modified, Damaged: s.Damaged, sys: s}
	if s.IsDir() {
		e.Type, e.Mode, e.Size = TypeDir, fs.ModeDir|0o755, 0
	}
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		r, err := s.Open()
		if err != nil {
			return nil, err
		}
		return io.NopCloser(contextReader{ctx, r}), nil
	}
	return e, nil
}

type cfbWriterOptions []cfb.WriterOption

// WithCFBWriterOptions passes options to the compound file writer, such as
// cfb.WithVersion. Other formats ignore them.
func WithCFBWriterOptions(opts ...cfb.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.cfb = append(c.cfb, opts...) })
}

func createCFB(w io.Writer, c *createConfig) (entryWriter, error) {
	return cfbWriter{cfb.NewWriter(w, c.cfb...)}, nil
}

// cfbWriter holds the content until the file is written, when closed. A
// compound file records no permissions, and times for storages only.
type cfbWriter struct{ w *cfb.Writer }

func (c cfbWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	if e.Type != TypeFile && e.Type != TypeDir {
		return unwritable("a " + e.Type.String() + " in a compound file")
	}
	names := strings.Split(strings.TrimRight(e.Name, "/"), "/")
	last := len(names) - 1
	parent, err := c.w.Root().At(names[:last]...)
	if err != nil {
		return err
	}
	if e.Type == TypeDir {
		_, err = parent.CreateStorage(names[last], cfb.Metadata{Modified: e.Modified})
		return err
	}
	var b bytes.Buffer
	if err := copyContent(ctx, &b, r, size); err != nil {
		return err
	}
	return parent.Add(names[last], b.Bytes())
}

func (c cfbWriter) close(ctx context.Context) error { return c.w.CloseContext(ctx) }

// hold reads a whole stream into memory, within MaxTotalSize, for a format
// that is read by offset.
func hold(ctx context.Context, in *input) error {
	max := totalLimit(in.cfg.limits)
	var b bytes.Buffer
	if _, err := b.ReadFrom(io.LimitReader(contextReader{ctx, in.r}, min(max, math.MaxInt64-1)+1)); err != nil {
		return err
	}
	if int64(b.Len()) > max {
		return &LimitError{Format: "cfb", Limit: "MaxTotalSize", Max: max, Value: int64(b.Len())}
	}
	in.ra, in.size = bytes.NewReader(b.Bytes()), int64(b.Len())
	return nil
}
