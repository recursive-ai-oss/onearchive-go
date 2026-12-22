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
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return brotli.NewWriter(w, levelOr(level, brotli.DefaultQuality))
		},
	})
}
