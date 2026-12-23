package brotli

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"os"
	"recursiveai.org/go/onearchive/internal/brotlibits"
	"testing"
	"testing/iotest"
)

func testFile(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// vectors are streams of the brotli tool and their content.
func vectors(t testing.TB) map[string][2][]byte {
	text, random := testFile(t, "words.txt"), testFile(t, "random.bin")
	m := map[string][2][]byte{}
	for name, want := range map[string][]byte{
		"words-q1": text, "words-q5": text, "words-q11": text, "words-w10": text,
		"random": random, "empty": {}, "a": []byte("a"),
	} {
		m[name] = [2][]byte{testFile(t, name+".br"), want}
	}
	return m
}

func TestTables(t *testing.T) {
	var transformBytes []byte
	for _, tr := range brotlibits.Transforms {
		transformBytes = append(append(transformBytes, tr.Prefix...), 0, tr.Kind)
		transformBytes = append(append(transformBytes, tr.Suffix...), 0)
	}
	// The lengths' CRC-32 values are stated in RFC 7932.
	for _, c := range []struct {
		name string
		data []byte
		crc  uint32
	}{
		{"dictionary", []byte(brotlibits.Dictionary), 0x5136cb04},
		{"Lut0", brotlibits.CtxLut0[:], 0x8e91efb7},
		{"Lut1", brotlibits.CtxLut1[:], 0xd01a32f4},
		{"Lut2", brotlibits.CtxLut2[:], 0x0dd7a0d6},
		{"transforms", transformBytes, 0x3d965f81},
	} {
		if got := crc32.ChecksumIEEE(c.data); got != c.crc {
			t.Errorf("%s: CRC-32 %#08x, want %#08x", c.name, got, c.crc)
		}
	}
}

func TestDecompress(t *testing.T) {
	for name, v := range vectors(t) {
		src, want := v[0], v[1]
		got, err := Decompress([]byte("prefix"), src)
		if err != nil || !bytes.Equal(got, append([]byte("prefix"), want...)) {
			t.Errorf("%s: Decompress: %d bytes, %v", name, len(got), err)
		}
		for kind, r := range map[string]io.Reader{
			"whole": NewReader(bytes.NewReader(src)),
			"bytes": iotest.OneByteReader(NewReader(iotest.OneByteReader(bytes.NewReader(src)))),
		} {
			if err := iotest.TestReader(r, want); err != nil {
				t.Errorf("%s: %s: %v", name, kind, err)
			}
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, NewReader(bytes.NewReader(src))); err != nil || !bytes.Equal(buf.Bytes(), want) {
			t.Errorf("%s: WriteTo: %d bytes, %v", name, buf.Len(), err)
		}
	}
}

// A Reader's window wraps around many times, so copies start before its
// beginning and run over its end.
func TestWindowWrap(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var data []byte
	for len(data) < 700<<10 {
		if back := rng.IntN(100 << 10); len(data) > back && rng.IntN(3) != 0 {
			from := len(data) - back - 1
			for i := range rng.IntN(600) {
				data = append(data, data[from+i])
			}
		} else {
			for range rng.IntN(30) {
				data = append(data, 'a'+byte(rng.IntN(20)))
			}
		}
	}
	for _, w := range []int{10, 16, 17, 18} {
		for _, q := range []int{2, 6, 10} {
			src, err := Compress(nil, data, q, WithWindowBits(w))
			if err != nil {
				t.Fatal(err)
			}
			for _, in := range []io.Reader{bytes.NewReader(src), iotest.HalfReader(bytes.NewReader(src))} {
				if got, err := io.ReadAll(NewReader(in)); err != nil || !bytes.Equal(got, data) {
					t.Fatalf("window %d, quality %d: Reader: %d bytes, %v", w, q, len(got), err)
				}
			}
		}
	}
}

// Decompress leaves the spare capacity beyond the content alone.
func TestDecompressSpare(t *testing.T) {
	for name, v := range vectors(t) {
		room := bytes.Repeat([]byte{0xaa}, len(v[1])+64)
		got, err := Decompress(room[:0], v[0])
		if err != nil || !bytes.Equal(got, v[1]) || !bytes.Equal(room[len(got):], bytes.Repeat([]byte{0xaa}, 64)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTruncated(t *testing.T) {
	for name, v := range vectors(t) {
		src := v[0]
		for n := 0; n < len(src); n += 1 + n/97 {
			_, errSlice := Decompress(nil, src[:n])
			_, errStream := io.ReadAll(NewReader(bytes.NewReader(src[:n])))
			for _, err := range []error{errSlice, errStream} {
				if !errors.Is(err, ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("%s cut to %d bytes: %v", name, n, err)
				}
			}
		}
	}
}

func TestTrailingData(t *testing.T) {
	v := vectors(t)["words-q5"]
	src := append(bytes.Clone(v[0]), "tail"...)
	if _, err := Decompress(nil, src); !errors.Is(err, ErrFormat) {
		t.Errorf("Decompress: %v", err)
	}
	for _, r := range []io.Reader{bytes.NewReader(src), iotest.OneByteReader(bytes.NewReader(src)),
		io.MultiReader(bytes.NewReader(v[0]), bytes.NewReader([]byte("tail")))} {
		if got, err := io.ReadAll(NewReader(r)); !errors.Is(err, ErrFormat) || !bytes.Equal(got, v[1]) {
			t.Errorf("Reader: %d bytes, %v", len(got), err)
		}
	}
	if got, err := Decompress(nil, src, WithTrailingData()); err != nil || !bytes.Equal(got, v[1]) {
		t.Errorf("Decompress with trailing data: %v", err)
	}
	under := bytes.NewReader(src)
	r := NewReader(under, WithTrailingData())
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, v[1]) {
		t.Fatalf("Reader with trailing data: %v", err)
	}
	rest, _ := io.ReadAll(under)
	if got := string(r.Buffered()) + string(rest); got != "tail" || r.InputOffset() != int64(len(v[0])) {
		t.Errorf("left %q after %d bytes", got, r.InputOffset())
	}
}

// Flushed data is returned before the Reader waits for more input.
func TestReadBeforeBlocking(t *testing.T) {
	// A stream header for 16 bits, then an uncompressed meta-block of "abc"
	// and nothing more.
	src := []byte{0x20, 0x00, 0x10, 'a', 'b', 'c'}
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write(src)
	got := make([]byte, 3)
	if _, err := io.ReadFull(NewReader(pr), got); err != nil || string(got) != "abc" {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestReaderLimits(t *testing.T) {
	zeros := testFile(t, "zeros-40m.br")
	text := vectors(t)["words-q11"]
	size := int64(len(text[1]))
	for _, c := range []struct {
		name   string
		src    []byte
		limits Limits
		limit  string // empty: decodes
	}{
		{"total", text[0], Limits{MaxTotalSize: size - 1}, "MaxTotalSize"},
		{"total exact", text[0], Limits{MaxTotalSize: size}, ""},
		{"window", text[0], Limits{MaxWindowSize: 1000}, "MaxWindowSize"},
		{"ratio is off by default", zeros, Limits{}, ""},
		{"ratio", zeros, Limits{MaxExpansionRatio: 1000}, "MaxExpansionRatio"},
		{"total in a later meta-block", zeros, Limits{MaxTotalSize: 30 << 20}, "MaxTotalSize"},
	} {
		_, errSlice := Decompress(nil, c.src, WithLimits(c.limits))
		_, errStream := io.Copy(io.Discard, NewReader(bytes.NewReader(c.src), WithLimits(c.limits)))
		for _, err := range []error{errSlice, errStream} {
			var le *LimitError
			if c.limit == "" && err != nil || c.limit != "" && (!errors.As(err, &le) || le.Limit != c.limit) {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestReaderCloseAndReset(t *testing.T) {
	v := vectors(t)["words-q11"]
	under := &closeRecorder{Reader: bytes.NewReader(v[0])}
	var r Reader // the zero Reader is usable after Reset
	r.Reset(under)
	for range 2 {
		_, _ = r.Read(make([]byte, 10)) // leave a stream half read
		r.Reset(bytes.NewReader(v[0]))
		if got, err := io.ReadAll(&r); err != nil || !bytes.Equal(got, v[1]) {
			t.Fatalf("%d bytes, %v", len(got), err)
		}
		if err := r.Close(); err != nil || under.closed {
			t.Fatalf("Close: %v; closed the source: %v", err, under.closed)
		}
		if _, err := r.Read(make([]byte, 1)); err == nil {
			t.Fatal("Read after Close")
		}
		r.Reset(under)
	}
}

func TestSourceError(t *testing.T) {
	v := vectors(t)["words-q11"]
	broken := errors.New("broken")
	r := NewReader(io.MultiReader(bytes.NewReader(v[0][:100]), iotest.ErrReader(broken)))
	if _, err := io.ReadAll(r); err != broken {
		t.Fatal(err)
	}
}

func FuzzDecompress(f *testing.F) {
	for _, v := range vectors(f) {
		f.Add(v[0])
	}
	f.Add(testFile(f, "zeros-40m.br"))
	f.Fuzz(func(t *testing.T, src []byte) {
		limits := WithLimits(Limits{MaxTotalSize: 1 << 20})
		got, err := Decompress(nil, src, limits)
		stream, streamErr := io.ReadAll(NewReader(iotest.HalfReader(bytes.NewReader(src)), limits))
		if (err == nil) != (streamErr == nil) {
			t.Fatalf("Decompress: %v; Reader: %v", err, streamErr)
		}
		if err == nil && !bytes.Equal(got, stream) {
			t.Fatal("Decompress and Reader differ")
		}
	})
}
