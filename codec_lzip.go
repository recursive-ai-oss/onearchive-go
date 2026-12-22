package onearchive

import (
	"io"

	"recursiveai.org/go/onearchive/lzip"
)

func init() {
	registerCodec(&codec{
		id: Lzip, extensions: []string{".lz"},
		// The version byte too: "LZIP" alone could start the name of a tar's first
		// entry.
		match: hasMagic([]byte("LZIP\x01")),
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return lzip.NewReader(r, lzip.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return lzip.NewWriter(w, levelOr(level, lzip.DefaultLevel))
		},
	})
}
