package onearchive

import (
	"context"
	"io"
	"math"

	"recursiveai.org/go/onearchive/rar"
)

func init() {
	registerContainer(&container{
		format: FormatRar, extensions: []string{".rar"}, peek: 6,
		// RAR 4 has the same start and is refused by the reader, by name.
		match: func(head []byte) int {
			if len(head) >= 6 && string(head[:6]) == "Rar!\x1a\x07" {
				return sureMatch
			}
			return noMatch
		},
		open: func(_ context.Context, in input) (entryReader, error) {
			src := in.stream()
			opts := append([]rar.ReaderOption{rar.WithLimits(in.cfg.limits)}, in.cfg.rar...)
			return &rarEntries{r: rar.NewReader(src, opts...), src: src, compressed: in.cfg.compressed}, nil
		},
	})
}

type rarReaderOptions []rar.ReaderOption

// WithRarReaderOptions passes options to the RAR reader, after those made from
// this package's, such as rar.WithVolumes for an archive in several volumes.
// They take effect at opening.
func WithRarReaderOptions(opts ...rar.ReaderOption) Option {
	return readOption(func(c *config) { c.rar = append(c.rar, opts...) })
}

type rarEntries struct {
	r          *rar.Reader
	src        io.Reader
	compressed bool
}

func (a *rarEntries) next(ctx context.Context) (*Entry, error) {
	h, err := a.r.NextContext(ctx)
	if err == io.EOF && a.compressed {
		if derr := drain(ctx, a.src); derr != nil {
			return nil, derr
		}
	}
	if err != nil {
		return nil, err
	}
	e := &Entry{
		Name: h.Name, Size: h.Size, Mode: h.Mode(), HasMode: h.HostOS != rar.Windows,
		Modified: h.Modified, Accessed: h.Accessed,
		UID: int64(min(h.UID, math.MaxInt64)), GID: int64(min(h.GID, math.MaxInt64)),
		Uname: h.UserName, Gname: h.GroupName,
		open: h.OpenContext, sys: h,
	}
	if h.SizeUnknown {
		e.Size = -1
	}
	if h.IsDir() {
		e.Type = TypeDir
	}
	switch h.Redirection {
	case rar.UnixSymlink, rar.WindowsSymlink, rar.WindowsJunction:
		e.Type, e.Linkname, e.Size = TypeSymlink, h.LinkTarget, 0
	case rar.HardLink:
		e.Type, e.Linkname, e.Size = TypeHardlink, h.LinkTarget, 0
	case rar.FileCopy:
		// A second file with the same content, stored once.
		e.Type, e.Linkname, e.Size, e.copied = TypeHardlink, h.LinkTarget, 0, true
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e, nil
}
