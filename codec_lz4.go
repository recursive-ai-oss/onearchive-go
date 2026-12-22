package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/lz4"
)

func init() {
	registerCodec(&codec{
		id: LZ4, extensions: []string{".lz4"}, match: hasMagic([]byte{0x04, 0x22, 0x4d, 0x18}),
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return lz4.NewReader(r, lz4.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return lz4.NewWriter(w, levelOr(level, lz4.DefaultLevel))
		},
	})
}
