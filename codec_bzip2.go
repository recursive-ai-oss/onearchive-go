package onearchive

import (
	"io"
	"strings"

	"recursiveai.org/go/onearchive/bzip2"
)

func init() {
	registerCodec(&codec{
		id: Bzip2, extensions: []string{".bz2"},
		// "BZh", the block size, then the magic number of a block or of the end
		// of the stream: "BZh" alone could start the name of a tar's first entry.
		match: func(head []byte) bool {
			if len(head) < 4 || string(head[:3]) != "BZh" || head[3] < '1' || head[3] > '9' {
				return false
			}
			rest := string(head[4:min(len(head), 10)])
			return strings.HasPrefix("1AY&SY", rest) || strings.HasPrefix("\x17\x72\x45\x38\x50\x90", rest)
		},
		open: func(r io.Reader, l Limits) (io.Reader, fileInfo, error) {
			return bzip2.NewReader(r, bzip2.WithLimits(l)), fileInfo{}, nil
		},
		compress: func(w io.Writer, level *int, _ fileInfo) (io.WriteCloser, error) {
			return bzip2.NewWriter(w, levelOr(level, bzip2.BestCompression))
		},
	})
}
