package onearchive

import (
	"context"

	"recursiveai.org/go/onearchive/ar"
)

func init() {
	registerContainer(&container{
		format: FormatAr, extensions: []string{".ar", ".a", ".deb"}, peek: 8,
		match: func(head []byte) int {
			if len(head) >= 8 && (string(head[:8]) == "!<arch>\n" || string(head[:8]) == "!<thin>\n") {
				return sureMatch
			}
			return noMatch
		},
		open: func(_ context.Context, in input) (entryReader, error) {
			return &arEntries{r: ar.NewReader(in.stream(), ar.WithLimits(in.cfg.limits))}, nil
		},
	})
}

type arEntries struct{ r *ar.Reader }

func (a *arEntries) next(ctx context.Context) (*Entry, error) {
	h, err := a.r.NextContext(ctx)
	if err != nil {
		return nil, err
	}
	e := &Entry{
		Name: h.Name, Size: h.Size, Mode: h.FileMode(), HasMode: h.UnixMode != ar.NoPermissions,
		Modified: h.Modified, UID: h.UID, GID: h.GID,
		open: h.OpenContext, sys: h,
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e, nil
}
