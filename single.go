package onearchive

import (
	"context"
	"io"
	"io/fs"

	"recursiveai.org/go/onearchive/internal/core"
)

// singleName is the entry name of a single compressed file: the one its header
// stores, else the file's name without its compression extension, else "data".
func singleName(info fileInfo, fileName string) string {
	if info.name != "" {
		return info.name
	}
	if rest, ext := splitName(fileName); ext != "" && rest != "" {
		return rest
	}
	return "data"
}

// singleEntry is the one entry of a compressed file whose content z gives.
func (a *Archive) singleEntry(z io.Reader, info fileInfo, cfg *config) entryReader {
	e := &Entry{Name: singleName(info, cfg.fileName), Size: -1, Mode: fs.FileMode(0o644), Modified: info.modified}
	limits := cfg.limits
	opened := false
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		r := z
		if opened {
			if a.ra == nil {
				return nil, streamedPast("single", e.Name)
			}
			var err error
			c := config{limits: limits}
			if r, _, err = a.decompress(io.NewSectionReader(a.ra, 0, a.size), &c); err != nil {
				return nil, err
			}
		}
		opened = true
		// The one entry is the whole total, so the smaller limit bounds it.
		l := limits
		name := ""
		if n := core.Resolve(l.MaxEntrySize, Unlimited); n < core.Resolve(l.MaxTotalSize, core.DefaultMaxTotalSize) {
			name = e.Name
		}
		l.MaxExpansionRatio = Unlimited // the codec judges it
		return core.ReadCloser(&metered{r: contextReader{ctx, r}, meter: core.NewMeter(l, "single", name)}), nil
	}
	return &oneEntry{e: e}
}

type oneEntry struct{ e *Entry }

func (o *oneEntry) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e := o.e
	if e == nil {
		return nil, io.EOF
	}
	o.e = nil
	return e, nil
}

// metered bounds what a reader gives.
type metered struct {
	r     io.Reader
	meter core.Meter
	err   error
}

func (m *metered) Read(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	n, err := m.r.Read(p)
	if lerr := m.meter.Add(n, 0); lerr != nil {
		m.err = lerr
		return 0, lerr
	}
	return n, err
}
