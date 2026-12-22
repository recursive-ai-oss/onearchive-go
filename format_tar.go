package onearchive

import (
	"context"
	"io"
	"strings"

	"recursiveai.org/go/onearchive/tar"
)

func init() {
	registerContainer(&container{
		format: FormatTar, extensions: []string{".tar"}, peek: 512,
		match: func(head []byte) int {
			switch {
			case !tar.ProbeBlock(head):
				return noMatch
			case string(head[257:262]) == "ustar":
				return sureMatch
			}
			return likelyMatch // V7 has no magic
		},
		open: func(_ context.Context, in input) (entryReader, error) {
			src := in.stream()
			return &tarEntries{r: tar.NewReader(src, tar.WithLimits(in.cfg.limits)), src: src, compressed: in.cfg.compressed}, nil
		},
	})
}

type tarEntries struct {
	r          *tar.Reader
	src        io.Reader
	compressed bool
}

func (t *tarEntries) next(ctx context.Context) (*Entry, error) {
	h, err := t.r.NextContext(ctx)
	if err == io.EOF && t.compressed {
		// The rest of the stream is read so that its checksum and length are
		// checked.
		if _, derr := io.Copy(io.Discard, contextReader{ctx, t.src}); derr != nil {
			return nil, derr
		}
	}
	if err != nil {
		return nil, err
	}
	e := &Entry{
		Name: h.Name, Linkname: h.Linkname, Size: h.Size, Mode: h.Mode(), HasMode: true,
		Modified: h.Modified, Accessed: h.Accessed,
		UID: h.UID, GID: h.GID, Uname: h.Uname, Gname: h.Gname, DevMajor: h.DevMajor, DevMinor: h.DevMinor,
		open: h.OpenContext, sys: h,
	}
	switch {
	case h.IsDir():
		e.Type = TypeDir
	case h.Type == tar.TypeSymlink:
		e.Type = TypeSymlink
	case h.Type == tar.TypeLink:
		e.Type = TypeHardlink
	case h.Type == tar.TypeChar:
		e.Type = TypeCharDevice
	case h.Type == tar.TypeBlock:
		e.Type = TypeBlockDevice
	case h.Type == tar.TypeFifo:
		e.Type = TypeFifo
	}
	if e.Type == TypeDir {
		if n := strings.TrimRight(e.Name, "/"); n != "" {
			e.Name = n
		}
	}
	if h.Sparse != tar.NotSparse {
		for _, g := range h.SparseRegions {
			e.data = append(e.data, region{g.Offset, g.Length})
		}
		e.sparse = true
	}
	return e, nil
}
