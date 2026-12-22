package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/xz"
)

func init() {
	registerCodec(&codec{
		id: XZ, extensions: []string{".xz"}, match: hasMagic([]byte{0xfd, '7', 'z', 'X', 'Z', 0}),
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return xz.NewReader(r, xz.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return xz.NewWriter(w, levelOr(level, lzma.DefaultPreset))
		},
	})
}
