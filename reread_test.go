package onearchive_test

import (
	"bytes"
	"io"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/lz4"
	"recursiveai.org/go/onearchive/lzip"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/xz"
	"recursiveai.org/go/onearchive/zip"
	"recursiveai.org/go/onearchive/zlib"
	"recursiveai.org/go/onearchive/zstd"
)

// stops reads r to its end or its error, then checks that nothing more comes.
func stops(t *testing.T, r io.Reader) {
	t.Helper()
	buf := make([]byte, 1000)
	var err error
	for calls := 0; err == nil; calls++ {
		if calls == 1<<16 {
			t.Fatal("no end and no error")
		}
		_, err = r.Read(buf)
	}
	refuses(t, r)
	if w, ok := r.(io.WriterTo); ok {
		if n, _ := w.WriteTo(io.Discard); n != 0 {
			t.Fatalf("WriteTo wrote %d bytes after %v", n, err)
		}
	}
}

// refuses checks that Read gives no data and an error, or io.EOF, every time.
func refuses(t *testing.T, r io.Reader) {
	t.Helper()
	buf := make([]byte, 1000)
	for range 3 {
		if n, err := r.Read(buf); n != 0 || err == nil {
			t.Fatalf("Read gave %d bytes and %v", n, err)
		}
	}
}

func closeTwice(t *testing.T, r io.Reader) {
	t.Helper()
	c, ok := r.(io.Closer)
	if !ok {
		return
	}
	c.Close()
	refuses(t, r)
	c.Close()
	refuses(t, r)
}

// damaged returns data and ways it can be broken.
func damaged(data []byte) map[string][]byte {
	flip := func(at int) []byte {
		b := bytes.Clone(data)
		b[at] ^= 0x55
		return b
	}
	return map[string][]byte{
		"whole": data, "empty": nil, "cut at the start": data[:3], "cut in half": data[:len(data)/2],
		"cut at the end": data[:len(data)-1], "first byte": flip(0), "early": flip(12), "middle": flip(len(data) / 2),
		"late": flip(len(data) - 3),
	}
}

func sampleData() []byte {
	var b []byte
	for i := 0; len(b) < 300_000; i++ {
		b = append(b, "the quick brown fox "[i%7:]...)
		b = append(b, byte(i), byte(i>>8))
	}
	return b
}

func TestReadAgain(t *testing.T) {
	data := sampleData()
	must := func(b []byte, err error) []byte {
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	params := func(v ppmd.Variant) ppmd.Params { return ppmd.Params{Variant: v, Order: 6, Memory: 1 << 20} }
	props := lzma.Properties{LC: 3, PB: 2, DictionarySize: 1 << 16}
	small := func() onearchive.Limits { return onearchive.Limits{MaxTotalSize: 100_000} }
	ppmdReader := func(v ppmd.Variant) func(io.Reader, bool) io.Reader {
		return func(r io.Reader, limited bool) io.Reader {
			var o []ppmd.ReaderOption
			if limited {
				o = append(o, ppmd.WithLimits(small()))
			}
			z, err := ppmd.NewReader(r, params(v), int64(len(data)), o...)
			if err != nil {
				t.Fatal(err)
			}
			return z
		}
	}
	ppmdData := func(v ppmd.Variant) []byte { return must(ppmd.Compress(nil, data, params(v))) }
	codecs := []struct {
		name string
		data []byte
		open func(r io.Reader, limited bool) io.Reader
	}{
		{"ppmd H", ppmdData(ppmd.VariantH), ppmdReader(ppmd.VariantH)},
		{"ppmd I", ppmdData(ppmd.VariantI), ppmdReader(ppmd.VariantI)},
		{"flate", must(flate.Compress(nil, data, 6)), func(r io.Reader, l bool) io.Reader {
			return flate.NewReader(r, pick(l, flate.WithLimits(small()))...)
		}},
		{"zlib", must(zlib.Compress(nil, data, 6)), func(r io.Reader, l bool) io.Reader {
			return zlib.NewReader(r, pick(l, zlib.WithLimits(small()))...)
		}},
		{"gzip", must(gzip.Compress(nil, data, 6)), func(r io.Reader, l bool) io.Reader {
			return gzip.NewReader(r, pick(l, gzip.WithLimits(small()))...)
		}},
		{"deflate64", must(deflate64.Compress(nil, data, 6)), func(r io.Reader, l bool) io.Reader {
			return deflate64.NewReader(r, pick(l, deflate64.WithLimits(small()))...)
		}},
		{"bzip2", must(bzip2.Compress(nil, data, 1)), func(r io.Reader, l bool) io.Reader {
			return bzip2.NewReader(r, pick(l, bzip2.WithLimits(small()))...)
		}},
		{"brotli", must(brotli.Compress(nil, data, 5)), func(r io.Reader, l bool) io.Reader {
			return brotli.NewReader(r, pick(l, brotli.WithLimits(small()))...)
		}},
		{"zstd", must(zstd.Compress(nil, data, 3)), func(r io.Reader, l bool) io.Reader {
			return zstd.NewReader(r, pick(l, zstd.WithLimits(small()))...)
		}},
		{"lz4", must(lz4.Compress(nil, data, 1)), func(r io.Reader, l bool) io.Reader {
			return lz4.NewReader(r, pick(l, lz4.WithLimits(small()))...)
		}},
		{"xz", must(xz.Compress(nil, data, 1)), func(r io.Reader, l bool) io.Reader {
			return xz.NewReader(r, pick(l, xz.WithLimits(small()))...)
		}},
		{"lzip", must(lzip.Compress(nil, data, 1)), func(r io.Reader, l bool) io.Reader {
			return lzip.NewReader(r, pick(l, lzip.WithLimits(small()))...)
		}},
		{"lzma", must(lzma.Compress(nil, data, 1)), func(r io.Reader, l bool) io.Reader {
			return lzma.NewReader(r, pick(l, lzma.WithLimits(small()))...)
		}},
		{"lzma raw", must(lzma.Compress(nil, data, 1))[13:], func(r io.Reader, l bool) io.Reader {
			z, err := lzma.NewRawReader(r, props, int64(len(data)), pick(l, lzma.WithLimits(small()))...)
			if err != nil {
				t.Fatal(err)
			}
			return z
		}},
		{"lzma2", lzma2Data(t, data), func(r io.Reader, l bool) io.Reader {
			z, err := lzma.NewLZMA2Reader(r, 16, pick(l, lzma.WithLimits(small()))...)
			if err != nil {
				t.Fatal(err)
			}
			return z
		}},
	}
	for _, c := range codecs {
		for _, limited := range []bool{false, true} {
			for kind, in := range damaged(c.data) {
				name := c.name + "/" + kind
				if limited {
					name += "/limited"
				}
				t.Run(name, func(t *testing.T) {
					r := c.open(bytes.NewReader(in), limited)
					stops(t, r)
					closeTwice(t, r)
					// Closed part way through, and before anything was read.
					for _, first := range []int{10, 0} {
						p := c.open(bytes.NewReader(in), limited)
						p.Read(make([]byte, first))
						closeTwice(t, p)
					}
					z, ok := r.(interface{ Reset(io.Reader) })
					if !ok || limited {
						return
					}
					// Reset after Close and after an error gives a working reader,
					// whichever other reader has had its memory since.
					other := c.open(bytes.NewReader(c.data), false)
					other.Read(make([]byte, 10))
					for range 2 {
						z.Reset(bytes.NewReader(c.data))
						if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
							t.Fatalf("after Reset: %d bytes, %v", len(got), err)
						}
						z.Reset(bytes.NewReader(in))
						stops(t, r)
					}
					rest, err := io.ReadAll(other)
					if err != nil || !bytes.Equal(rest, data[10:]) {
						t.Fatalf("the other reader: %d bytes, %v", len(rest), err)
					}
				})
			}
		}
	}
}

func pick[T any](on bool, o T) []T {
	if on {
		return []T{o}
	}
	return nil
}

func lzma2Data(t *testing.T, data []byte) []byte {
	var b bytes.Buffer
	w, err := lzma.NewLZMA2Writer(&b, 1)
	if err == nil {
		_, err = w.Write(data)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The content readers of containers, on a whole archive and on broken ones.
func TestReadEntryAgain(t *testing.T) {
	data := sampleData()
	archives := map[string][]byte{}
	for name, m := range map[string]zip.Method{"store": zip.Store, "deflate": zip.Deflate, "deflate64": zip.Deflate64,
		"bzip2": zip.BZip2, "lzma": zip.LZMA, "zstd": zip.Zstd, "xz": zip.XZ, "ppmd": zip.PPMd} {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		if err := w.Add(&zip.Header{Name: "a", Method: m}, data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		archives["zip "+name] = b.Bytes()
	}
	for name, m := range map[string]sevenzip.Method{"lzma": sevenzip.LZMA, "lzma2": sevenzip.LZMA2, "ppmd": sevenzip.PPMd,
		"bzip2": sevenzip.BZip2, "deflate": sevenzip.Deflate, "aes": sevenzip.LZMA2} {
		opts := []sevenzip.WriterOption{sevenzip.WithMethod(m)}
		if name == "aes" {
			opts = append(opts, sevenzip.WithEncryption("password"), sevenzip.WithKeyDerivationPower(4))
		}
		var b bytes.Buffer
		w, err := onearchive.NewWriter(&b, onearchive.WithFormat(onearchive.FormatSevenZip), onearchive.WithSevenZipWriterOptions(opts...))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"a", "b"} {
			if err := w.Add(&onearchive.Entry{Name: n}, data); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		archives["7z "+name] = b.Bytes()
	}
	for name, f := range map[string]onearchive.Format{"tar": onearchive.FormatTar, "cpio": onearchive.FormatCpio,
		"ar": onearchive.FormatAr, "iso": onearchive.FormatISO} {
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
	for name, whole := range archives {
		for kind, in := range damaged(whole) {
			for _, limit := range []int64{0, 100_000} {
				t.Run(name+"/"+kind, func(t *testing.T) {
					a, err := onearchive.OpenBytes(in, onearchive.WithPassword("password"), onearchive.WithLimits(onearchive.Limits{MaxTotalSize: limit}))
					if err != nil {
						return
					}
					defer a.Close()
					for e, err := range a.Entries() {
						if err != nil {
							return
						}
						for range 2 {
							r, err := e.Open()
							if err != nil {
								break
							}
							stops(t, r)
							closeTwice(t, r)
						}
						if r, err := e.Open(); err == nil {
							r.Read(make([]byte, 10))
							closeTwice(t, r)
						}
					}
				})
			}
		}
	}
}
