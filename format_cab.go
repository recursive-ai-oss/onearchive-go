package onearchive

import (
	"context"

	"recursiveai.org/go/onearchive/cab"
)

func init() {
	registerContainer(&container{
		format: FormatCab, extensions: []string{".cab"}, peek: 26,
		// The signature and a reserved zero field; version 1.3 makes it sure
		// ([MS-CAB] 2.2).
		match: func(head []byte) int {
			switch {
			case len(head) < 8 || string(head[:8]) != "MSCF\x00\x00\x00\x00":
				return noMatch
			case len(head) >= 26 && head[24] == 3 && head[25] == 1:
				return sureMatch
			}
			return likelyMatch
		},
		open: openCab,
	})
}

type cabReaderOptions []cab.ReaderOption

// WithCabReaderOptions passes options to the cabinet reader, after those made
// from this package's. They take effect at opening.
func WithCabReaderOptions(opts ...cab.ReaderOption) Option {
	return openOption(func(c *config) { c.cab = append(c.cab, opts...) })
}

func openCab(ctx context.Context, in input) (entryReader, error) {
	if err := hold(ctx, &in, "cab"); err != nil {
		return nil, err
	}
	opts := append([]cab.ReaderOption{cab.WithLimits(in.cfg.limits)}, in.cfg.cab...)
	r, err := cab.NewReaderContext(ctx, in.ra, in.size, opts...)
	if err != nil {
		return nil, err
	}
	var list listed
	for h, err := range r.Entries() {
		if err != nil {
			return nil, err
		}
		// A cabinet holds files only, with MS-DOS attributes for permissions.
		list = append(list, &Entry{Name: h.Name, Size: h.Size, Mode: 0o644, Modified: h.Modified,
			open: h.OpenContext, sys: h})
	}
	return &list, nil
}
