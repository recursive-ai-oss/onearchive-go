package zstd_test

import (
	"bytes"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/zstd"
)

// Readers share block decoders through the package.
func TestCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	compress := func(data []byte) []byte {
		out, err := zstd.Compress(nil, data, 3)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	a, b := compress(first), compress(second)
	// closetest reads through WriteTo; the second run hides it, to read
	// through Read.
	for name, wrap := range map[string]func(*zstd.Reader) io.ReadCloser{
		"WriteTo": func(z *zstd.Reader) io.ReadCloser { return z },
		"Read":    func(z *zstd.Reader) io.ReadCloser { return struct{ io.ReadCloser }{z} },
	} {
		t.Run(name, func(t *testing.T) {
			closetest.Run(t, closetest.Case{
				Open:  func(src *closetest.Source) io.ReadCloser { return wrap(zstd.NewReader(src)) },
				Input: a, First: first, Before: 1000,
				Other:  func() io.ReadCloser { return wrap(zstd.NewReader(bytes.NewReader(b))) },
				Second: second,
			})
		})
	}
}

func TestCloseFromWriteTo(t *testing.T) {
	data := closetest.Data(3, 200<<10)
	src, err := zstd.Compress(nil, data, 3)
	if err != nil {
		t.Fatal(err)
	}
	z := zstd.NewReader(bytes.NewReader(src))
	var n int
	_, err = z.WriteTo(writerFunc(func(p []byte) (int, error) {
		n += len(p)
		z.Close()
		return len(p), nil
	}))
	if err == nil || n == len(data) {
		t.Errorf("WriteTo went on after Close: %d of %d bytes, %v", n, len(data), err)
	}
	z.Reset(bytes.NewReader(src))
	if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, data) {
		t.Errorf("after Reset: %d bytes, %v", len(got), err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
