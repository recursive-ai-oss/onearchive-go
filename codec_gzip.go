package onearchive

import (
	"io"
	"path"
	"strings"

	"recursiveai.org/go/onearchive/gzip"
)

func init() {
	registerCodec(&codec{
		id: Gzip, extensions: []string{".gz"}, match: hasMagic([]byte{0x1f, 0x8b}),
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			z := gzip.NewReader(r, gzip.WithLimits(l))
			h, err := z.Header()
			if err != nil {
				return nil, fileInfo{}, err
			}
			return z, fileInfo{name: h.Name, modified: h.ModTime}, nil
		},
		compress: func(w io.Writer, level *int, info fileInfo) (io.WriteCloser, error) {
			z, err := gzip.NewWriter(w, levelOr(level, gzip.DefaultLevel))
			if err != nil {
				return nil, err
			}
			z.OS = 255 // unknown, so that the output is the same everywhere
			z.ModTime = info.modified
			// The header holds Latin-1: a name it cannot hold is left out.
			if info.name != "" {
				if n := path.Base(info.name); !strings.ContainsFunc(n, func(r rune) bool { return r == 0 || r > 0xFF }) {
					z.Name = n
				}
			}
			return z, nil
		},
	})
}
