package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/lzma"
)

func init() {
	registerCodec(&codec{
		id: LZMA, extensions: []string{".lzma"},
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return lzma.NewReader(r, lzma.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return lzma.NewWriter(w, levelOr(level, lzma.DefaultPreset))
		},
	})
}
