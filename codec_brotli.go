package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/brotli"
)

func init() {
	registerCodec(&codec{
		id: Brotli, extensions: []string{".br"},
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return brotli.NewReader(r, brotli.WithLimits(l)), fileInfo{}, nil
		},
	})
}
