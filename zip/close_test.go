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

// Next would give the decoder back while a Read is using it.
func TestStreamReaderNextDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	for _, m := range []zip.Method{zip.Deflate, zip.Zstd, zip.PPMd} {
		t.Run(m.String(), func(t *testing.T) {
			archive := func(data []byte) []byte {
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
			open := func(src io.Reader) *zip.StreamReader {
				s := zip.NewStreamReader(src)
				if _, err := s.Next(); err != nil {
					t.Fatal(err)
				}
				return s
			}
			a, b := archive(first), archive(second)
			for range 4 {
				src := closetest.NewSource(a)
				s := open(src)
				head := make([]byte, 1000)
				if _, err := io.ReadFull(s, head); err != nil {
					t.Fatal(err)
				}
				var rest []byte
				var failed error
				done := src.BlockIn(func() { rest, failed = io.ReadAll(s) })
				if _, err := s.Next(); err == nil || err == io.EOF {
					t.Errorf("Next during Read: %v", err)
				}
				if _, err := s.Read(head[:1]); err == nil || err == io.EOF {
					t.Errorf("a second Read: %v", err)
				}
				other := open(bytes.NewReader(b))
				part := make([]byte, len(second)/2)
				_, err := io.ReadFull(other, part)
				src.LetGo()
				<-done
				tail, terr := io.ReadAll(other)
				if err != nil || terr != nil || !bytes.Equal(append(part, tail...), second) {
					t.Fatalf("the other reader was damaged: %v, %v", err, terr)
				}
				if failed != nil || !bytes.Equal(append(head, rest...), first) {
					t.Fatalf("the pending Read: %d bytes, %v", len(rest), failed)
				}
				if _, err := s.Next(); err != io.EOF {
					t.Errorf("Next after the Read: %v", err)
				}
			}
		})
	}
}
