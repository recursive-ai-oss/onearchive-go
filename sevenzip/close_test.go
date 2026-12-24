package sevenzip_test

import (
	"bytes"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/sevenzip"
)

// The entries of one solid folder share its idle decoders.
func TestCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	for _, m := range []sevenzip.Method{sevenzip.Copy, sevenzip.LZMA2, sevenzip.PPMd} {
		t.Run(m.String(), func(t *testing.T) {
			var b bytes.Buffer
			w := sevenzip.NewWriter(&b, sevenzip.WithMethod(m))
			err := w.Add(&sevenzip.Header{Name: "a"}, first)
			if err == nil {
				err = w.Add(&sevenzip.Header{Name: "b"}, second)
			}
			if err == nil {
				err = w.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			data := b.Bytes()
			var entries []*sevenzip.Entry // of the archive opened last
			open := func(src io.ReaderAt, i int) io.ReadCloser {
				if src != nil {
					r, err := sevenzip.NewReader(src, int64(len(data)))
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
				}
				rc, err := entries[i].Open()
				if err != nil {
					t.Fatal(err)
				}
				return rc
			}
			var last *closetest.Source
			closetest.Run(t, closetest.Case{
				Open: func(src *closetest.Source) io.ReadCloser {
					// The reader made to learn the error after Close
					// must not replace the one under test.
					keep := entries
					rc := open(src, 0)
					if last != nil && keep != nil {
						entries = keep
					}
					last = src
					return rc
				},
				Input: data, First: first, Before: 1000,
				Other:  func() io.ReadCloser { return open(nil, 1) },
				Second: second,
				Closed: fs.ErrClosed,
			})
		})
	}
}
