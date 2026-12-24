package zip_test

import (
	"bytes"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/zip"
)

func TestCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	archive := func(m zip.Method, data []byte) []byte {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		err := w.Add(&zip.Header{Name: "a", Method: m}, data)
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	open := func(src io.ReaderAt, size int) io.ReadCloser {
		r, err := zip.NewReader(src, int64(size))
		if err != nil {
			t.Fatal(err)
		}
		for e, err := range r.Entries() {
			if err != nil {
				t.Fatal(err)
			}
			rc, err := e.Open()
			if err != nil {
				t.Fatal(err)
			}
			return rc
		}
		t.Fatal("no entry")
		return nil
	}
	for _, m := range []zip.Method{zip.Store, zip.Deflate, zip.Deflate64, zip.BZip2, zip.LZMA, zip.Zstd, zip.XZ, zip.PPMd} {
		t.Run(m.String(), func(t *testing.T) {
			a, b := archive(m, first), archive(m, second)
			c := closetest.Case{
				Open:   func(src *closetest.Source) io.ReadCloser { return open(src, len(a)) },
				Input:  a,
				First:  first,
				Before: 1000,
				Other:  func() io.ReadCloser { return open(bytes.NewReader(b), len(b)) },
				Second: second,
				Closed: fs.ErrClosed,
			}
			if m == zip.BZip2 {
				c.Before = 0 // one block, read whole before any of it is given
			}
			closetest.Run(t, c)
		})
	}
}
