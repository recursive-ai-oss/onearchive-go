package onearchive_test

import (
	"bytes"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/lz4"
	"recursiveai.org/go/onearchive/lzip"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/xz"
	"recursiveai.org/go/onearchive/zlib"
)

// Every codec reader with a Close, closed while it is being read. Those of
// ppmd and zstd are tested in their packages.
func TestCodecCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	delta := func(data []byte) ([]byte, error) {
		c, err := filter.NewDeltaEncoder(4)
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		w := filter.NewWriter(&b, c)
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
		err = w.Close()
		return b.Bytes(), err
	}
	lzma2 := func(data []byte) ([]byte, error) { return lzma2Data(t, data), nil }
	codecs := []struct {
		name     string
		compress func([]byte) ([]byte, error)
		open     func(io.Reader) io.ReadCloser
		before   int   // read before the source blocks; 0 where it is read whole
		closed   error // nil for an error of the package's own
	}{
		{"flate", func(b []byte) ([]byte, error) { return flate.Compress(nil, b, 6) },
			func(r io.Reader) io.ReadCloser { return flate.NewReader(r) }, 1000, fs.ErrClosed},
		{"zlib", func(b []byte) ([]byte, error) { return zlib.Compress(nil, b, 6) },
			func(r io.Reader) io.ReadCloser { return zlib.NewReader(r) }, 1000, fs.ErrClosed},
		{"gzip", func(b []byte) ([]byte, error) { return gzip.Compress(nil, b, 6) },
			func(r io.Reader) io.ReadCloser { return gzip.NewReader(r) }, 1000, fs.ErrClosed},
		{"deflate64", func(b []byte) ([]byte, error) { return deflate64.Compress(nil, b, 6) },
			func(r io.Reader) io.ReadCloser { return deflate64.NewReader(r) }, 1000, fs.ErrClosed},
		{"brotli", func(b []byte) ([]byte, error) { return brotli.Compress(nil, b, 5) },
			func(r io.Reader) io.ReadCloser { return brotli.NewReader(r) }, 1000, fs.ErrClosed},
		{"bzip2", func(b []byte) ([]byte, error) { return bzip2.Compress(nil, b, 9) },
			func(r io.Reader) io.ReadCloser { return bzip2.NewReader(r) }, 0, nil},
		{"lzma", func(b []byte) ([]byte, error) { return lzma.Compress(nil, b, 1) },
			func(r io.Reader) io.ReadCloser { return lzma.NewReader(r) }, 1000, fs.ErrClosed},
		{"lzma2", lzma2, func(r io.Reader) io.ReadCloser {
			z, err := lzma.NewLZMA2Reader(r, 16)
			if err != nil {
				t.Fatal(err)
			}
			return z
		}, 1000, fs.ErrClosed},
		{"xz", func(b []byte) ([]byte, error) { return xz.Compress(nil, b, 1) },
			func(r io.Reader) io.ReadCloser { return xz.NewReader(r) }, 1000, fs.ErrClosed},
		{"lzip", func(b []byte) ([]byte, error) { return lzip.Compress(nil, b, 1) },
			func(r io.Reader) io.ReadCloser { return lzip.NewReader(r) }, 1000, fs.ErrClosed},
		{"lz4", func(b []byte) ([]byte, error) { return lz4.Compress(nil, b, 1) },
			func(r io.Reader) io.ReadCloser { return lz4.NewReader(r) }, 0, nil},
		{"filter", delta, func(r io.Reader) io.ReadCloser {
			c, err := filter.NewDeltaDecoder(4)
			if err != nil {
				t.Fatal(err)
			}
			return filter.NewReader(r, c)
		}, 1000, fs.ErrClosed},
	}
	for _, c := range codecs {
		a, err := c.compress(first)
		if err != nil {
			t.Fatal(c.name, err)
		}
		b, err := c.compress(second)
		if err != nil {
			t.Fatal(c.name, err)
		}
		run := func(name string, open func(io.Reader) io.ReadCloser) {
			t.Run(name, func(t *testing.T) {
				closetest.Run(t, closetest.Case{
					Open:  func(src *closetest.Source) io.ReadCloser { return open(src) },
					Input: a, First: first, Before: c.before,
					Other:  func() io.ReadCloser { return open(bytes.NewReader(b)) },
					Second: second,
					Closed: c.closed,
				})
			})
		}
		run(c.name+"/Read", func(r io.Reader) io.ReadCloser { return struct{ io.ReadCloser }{c.open(r)} })
		if _, ok := c.open(bytes.NewReader(a)).(io.WriterTo); ok {
			run(c.name+"/WriteTo", c.open)
		}
	}
}

// The entry readers of this package, over each kind of input.
func TestEntryCloseRace(t *testing.T) {
	data := closetest.Data(3, 8<<10)
	archives := map[string][]byte{"cabinet": storedCabinet()}
	for name, f := range map[string]onearchive.Format{
		"tar": onearchive.FormatTar, "cpio": onearchive.FormatCpio, "ar": onearchive.FormatAr,
		"iso": onearchive.FormatISO, "zip": onearchive.FormatZip, "7z": onearchive.FormatSevenZip,
		"compound file": onearchive.FormatCFB,
	} {
		var b bytes.Buffer
		w, err := onearchive.NewWriter(&b, onearchive.WithFormat(f))
		if err == nil {
			err = w.Add(&onearchive.Entry{Name: "a"}, data)
		}
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			t.Fatal(name, err)
		}
		archives[name] = b.Bytes()
	}
	packed, err := gzip.Compress(nil, data, 6)
	if err != nil {
		t.Fatal(err)
	}
	archives["single file"] = packed
	packed, err = gzip.Compress(nil, archives["tar"], 6)
	if err != nil {
		t.Fatal(err)
	}
	archives["compressed tar"] = packed

	for name, archive := range archives {
		for _, stream := range []bool{false, true} {
			kind := name
			if stream {
				kind += "/forward"
			}
			t.Run(kind, func(t *testing.T) {
				closetest.Race(t, func() io.ReadCloser {
					a, err := onearchive.OpenBytes(archive)
					if stream {
						a, err = onearchive.NewStreamReader(struct{ io.Reader }{bytes.NewReader(archive)})
					}
					if err != nil {
						t.Fatal(err)
					}
					for e, err := range a.Entries() {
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
				})
			})
		}
	}
}
