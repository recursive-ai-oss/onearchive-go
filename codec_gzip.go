package onearchive

import (
	"io"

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
	})
}
