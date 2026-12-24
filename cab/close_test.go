package cab_test

import (
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/cab"
	"recursiveai.org/go/onearchive/internal/closetest"
)

// The files of one folder share its idle decoders.
func TestCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	both := append(append([]byte(nil), first...), second...)
	compressed := folder{method: 1}
	for _, b := range stored(both, 32768).blocks {
		compressed.blocks = append(compressed.blocks, mszip(b.data))
	}
	for name, f := range map[string]folder{"stored": stored(both, 32768), "mszip": compressed} {
		t.Run(name, func(t *testing.T) {
			data := build([]folder{f}, []file{{name: "a", size: len(first)}, {name: "b", offset: len(first), size: len(second)}})
			var entries []*cab.Entry // of the cabinet opened last
			open := func(i int) io.ReadCloser {
				rc, err := entries[i].Open()
				if err != nil {
					t.Fatal(err)
				}
				return rc
			}
			closetest.Run(t, closetest.Case{
				Open: func(src *closetest.Source) io.ReadCloser {
					r, err := cab.NewReader(src, int64(len(data)))
					if err != nil {
						t.Fatal(err)
					}
					entries = nil
					for e, err := range r.Entries() {
						if err != nil {
							t.Fatal(err)
						}
						entries = append(entries, e)
					}
					return open(0)
				},
				Input: data, First: first, Before: 1000,
				Other:  func() io.ReadCloser { return open(1) },
				Second: second,
				Closed: fs.ErrClosed,
			})
		})
	}
}
