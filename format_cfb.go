package onearchive

import (
	"context"
	"io"
	"io/fs"

	"recursiveai.org/go/onearchive/cfb"
)

func init() {
	registerContainer(&container{
		format: FormatCFB, extensions: []string{".cfb", ".doc", ".xls", ".ppt", ".msg", ".msi"}, peek: 8,
		match: func(head []byte) int {
			if len(head) >= 8 && string(head[:8]) == "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1" {
				return sureMatch
			}
			return noMatch
		},
		open: func(ctx context.Context, in input) (entryReader, error) {
			if in.ra == nil {
				return nil, &UnsupportedError{Format: "cfb", Feature: "compound files from a stream that cannot be read at any offset"}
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
