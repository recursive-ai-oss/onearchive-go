package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/zstd"
)

func init() {
	registerCodec(&codec{
		id: Zstd, extensions: []string{".zst", ".zstd"}, match: hasMagic([]byte{0x28, 0xb5, 0x2f, 0xfd}),
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return zstd.NewReader(r, zstd.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return zstd.NewWriter(w, levelOr(level, zstd.DefaultLevel), zstd.WithChecksum())
		},
	})
}
