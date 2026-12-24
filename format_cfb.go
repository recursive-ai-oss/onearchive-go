package onearchive

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"

	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/internal/core"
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
			if err := hold(ctx, &in, "cfb"); err != nil {
				return nil, err
			}
			opts := []cfb.ReaderOption{cfb.WithLimits(in.cfg.limits)}
			if in.cfg.recovery {
				opts = append(opts, cfb.WithRecovery())
			}
			r, err := cfb.NewReaderContext(ctx, in.ra, in.size, opts...)
			if err != nil {
				return nil, err
			}
			c := &cfbEntries{root: r.Root()}
			paths := map[*cfb.Entry]string{}
			// The walk of cfb.Entry.All, which also keeps each component's name.
			type level struct {
				up   *cfbPlace
				rest []*cfb.Entry
			}
			stack := []level{{rest: slices.Collect(r.Root().Children())}}
			for len(stack) > 0 {
				top := &stack[len(stack)-1]
				if len(top.rest) == 0 {
					stack = stack[:len(stack)-1]
					continue
				}
				s := top.rest[0]
				top.rest = top.rest[1:]
				p := &cfbPlace{up: top.up, name: cfb.NameFromUTF16(s.RawName), path: s.SafeName()}
				if p.up != nil {
					p.path = p.up.path + "/" + p.path
				}
				c.rest = append(c.rest, named{p, s})
				paths[s] = p.path
				if s.IsDir() {
					stack = append(stack, level{p, slices.Collect(s.Children())})
				}
			}
			c.found = cfbDamage(r.Damage(), paths)
			return c, nil
		},
	})
}

type cfbEntries struct {
	root  *cfb.Entry
	rest  []named
	found []Damage // by recovery
}

func (c *cfbEntries) adopt(a *Archive) { a.root = c.root }

type named struct {
	place *cfbPlace
	entry *cfb.Entry
}

func (c *cfbEntries) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(c.rest) == 0 {
		return nil, io.EOF
	}
	place, s := c.rest[0].place, c.rest[0].entry
	c.rest = c.rest[1:]
	e := &Entry{Name: place.path, cfb: place, Size: s.Size, Mode: 0o644, Modified: s.Modified, Damaged: s.Damaged, sys: s}
	if s.IsDir() {
		e.Type, e.Mode, e.Size = TypeDir, fs.ModeDir|0o755, 0
	}
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		r, err := s.Open()
		if err != nil {
			return nil, err
		}
		return core.ReadCloser(contextReader{ctx, r}), nil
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
	return &cfbWriter{w: cfb.NewWriter(w, c.cfb...)}, nil
}

// cfbWriter holds the content until the file is written, when closed. A
// compound file records no permissions, and times for storages only.
type cfbWriter struct {
	w      *cfb.Writer
	rooted bool // the root has the metadata of a copied file's
}

func (c *cfbWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	if e.Type != TypeFile && e.Type != TypeDir {
		return reject(unwritable("a " + e.Type.String() + " in a compound file"))
	}
	names := strings.Split(strings.TrimRight(e.Name, "/"), "/")
	last := len(names) - 1
	parent, err := c.w.Root().At(names[:last]...)
	if err != nil {
		return refused(err)
	}
	if e.Type == TypeDir {
		_, err = parent.CreateStorage(names[last], cfb.Metadata{Modified: e.Modified})
		return refused(err)
	}
	var b bytes.Buffer
	if err := copyContent(ctx, &b, r, size); err != nil {
		return err
	}
	return refused(parent.Add(names[last], b.Bytes()))
}

func (c *cfbWriter) close(ctx context.Context) error { return c.w.CloseContext(ctx) }
