package lzma_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/lzma"
)

type vector struct {
	name   string
	packed []byte
	size   int
	sum    string
}

func vectors(t testing.TB) []vector {
	manifest, err := os.ReadFile("../testdata/lzma/manifest.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var all []vector
	for line := range strings.Lines(string(manifest)) {
		f := strings.Fields(line)
		size, err := strconv.Atoi(f[1])
		if err != nil {
			t.Fatal(err)
		}
		packed, err := os.ReadFile("../testdata/lzma/" + f[0])
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, vector{f[0], packed, size, f[2]})
	}
	return all
}

func named(t testing.TB, name string) vector {
	for _, v := range vectors(t) {
		if v.name == name {
			return v
		}
	}
	t.Fatalf("no vector %s", name)
	return vector{}
}

func (v vector) lzma2() bool { return strings.HasSuffix(v.name, ".lzma2") }

// property is the LZMA2 property of the vectors, 64 KiB.
const property = 8

func (v vector) decompress(dst, src []byte, opts ...lzma.ReaderOption) ([]byte, error) {
	if v.lzma2() {
		return lzma.DecompressLZMA2(dst, src, property, opts...)
	}
	return lzma.Decompress(dst, src, opts...)
}

type decoder interface {
	io.ReadCloser
	io.WriterTo
	Reset(io.Reader)
	InputOffset() int64
	Buffered() []byte
}

func (v vector) reader(t testing.TB, r io.Reader, opts ...lzma.ReaderOption) decoder {
	if v.lzma2() {
		z, err := lzma.NewLZMA2Reader(r, property, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return z
	}
	return lzma.NewReader(r, opts...)
}

func (v vector) check(t *testing.T, how string, got []byte, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", how, err)
	}
	if len(got) != v.size || fmt.Sprintf("%x", sha256.Sum256(got)) != v.sum {
		t.Fatalf("%s: %d bytes of the wrong content, want %d", how, len(got), v.size)
	}
}

func TestDecode(t *testing.T) {
	for _, v := range vectors(t) {
		t.Run(v.name, func(t *testing.T) {
			got, err := v.decompress(nil, v.packed)
			v.check(t, "Decompress", got, err)

			prefix := []byte("prefix")
			room := append(make([]byte, 0, len(prefix)+v.size), prefix...)
			got, err = v.decompress(room, v.packed)
			if err != nil || string(got[:len(prefix)]) != "prefix" {
				t.Fatalf("append: %v", err)
			}
			v.check(t, "append", got[len(prefix):], nil)
			if v.size > 0 && &got[0] != &room[0] {
				t.Error("a destination with room was not used")
			}

			z := v.reader(t, bytes.NewReader(v.packed))
			for _, how := range []string{"io.ReadAll", "after Reset"} {
				got, err = io.ReadAll(z)
				v.check(t, how, got, err)
				if z.InputOffset() != int64(len(v.packed)) {
					t.Errorf("%s: InputOffset %d of %d", how, z.InputOffset(), len(v.packed))
				}
				z.Reset(iotest.OneByteReader(bytes.NewReader(v.packed)))
			}
			var b bytes.Buffer
			_, err = z.WriteTo(&b)
			v.check(t, "WriteTo", b.Bytes(), err)

			z.Reset(iotest.DataErrReader(bytes.NewReader(v.packed)))
			got, err = io.ReadAll(iotest.OneByteReader(z))
			v.check(t, "one byte at a time", got, err)
			if err := z.Close(); err != nil {
				t.Error(err)
			}
			if _, err := z.Read(make([]byte, 1)); err == nil {
				t.Error("Read after Close")
			}
		})
	}
}

// The .lzma header may declare the size, with the end marker still there, and a
// bare stream is the file without its header.
func TestKnownSizeAndRaw(t *testing.T) {
	v := named(t, "mixed.lzma")
	known := bytes.Clone(v.packed)
	binary.LittleEndian.PutUint64(known[5:], uint64(v.size))
	got, err := lzma.Decompress(nil, known)
	v.check(t, "known size", got, err)
	got, err = io.ReadAll(lzma.NewReader(iotest.OneByteReader(bytes.NewReader(known))))
	v.check(t, "known size, streamed", got, err)

	for _, delta := range []int{-1, 1} {
		binary.LittleEndian.PutUint64(known[5:], uint64(v.size+delta))
		if _, err := lzma.Decompress(nil, known); !errors.Is(err, lzma.ErrFormat) {
			t.Errorf("size off by %d: %v", delta, err)
		}
	}

	p, err := lzma.ParseProperties(v.packed[:lzma.PropertiesSize])
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{-1, int64(v.size)} {
		got, err = lzma.DecompressRaw(nil, v.packed[13:], p, size)
		v.check(t, "raw", got, err)
		z, err := lzma.NewRawReader(bytes.NewReader(v.packed[13:]), p, size)
		if err != nil {
			t.Fatal(err)
		}
		got, err = io.ReadAll(z)
		v.check(t, "raw reader", got, err)
		z.Reset(bytes.NewReader(v.packed[13:]))
		got, err = io.ReadAll(z)
		v.check(t, "raw reader reset", got, err)
	}
}

func TestTruncated(t *testing.T) {
	for _, v := range vectors(t) {
		step := 1 + len(v.packed)/80
		for n := 0; n < len(v.packed); n += step {
			for _, cut := range []int{n, len(v.packed) - 1 - n/step%16} {
				if cut < 0 {
					continue
				}
				_, err := v.decompress(nil, v.packed[:cut])
				// The end marker's last bytes can be missing without a symbol
				// being cut, but never without an error.
				if !errors.Is(err, lzma.ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("%s cut at %d: %v", v.name, cut, err)
				}
				_, err = io.ReadAll(v.reader(t, bytes.NewReader(v.packed[:cut])))
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("%s cut at %d, streamed: %v", v.name, cut, err)
				}
			}
		}
	}
}

// Damaged input ends in an error or in other content, never in a panic.
func TestDamaged(t *testing.T) {
	for _, v := range vectors(t) {
		for i := 0; i < len(v.packed); i += 1 + len(v.packed)/100 {
			bad := bytes.Clone(v.packed)
			bad[i] ^= 0x41
			v.decompress(nil, bad)
			io.Copy(io.Discard, v.reader(t, iotest.HalfReader(bytes.NewReader(bad))))
		}
	}
}

func TestTrailingData(t *testing.T) {
	for _, v := range vectors(t) {
		longer := append(bytes.Clone(v.packed), "tail"...)
		if _, err := v.decompress(nil, longer); !errors.Is(err, lzma.ErrFormat) {
			t.Errorf("%s: %v", v.name, err)
		}
		got, err := v.decompress(nil, longer, lzma.WithTrailingData())
		v.check(t, v.name, got, err)
		z := v.reader(t, bytes.NewReader(longer), lzma.WithTrailingData())
		got, err = io.ReadAll(z)
		v.check(t, v.name, got, err)
		if z.InputOffset() != int64(len(v.packed)) || string(z.Buffered()) != "tail" {
			t.Errorf("%s: used %d, buffered %q", v.name, z.InputOffset(), z.Buffered())
		}
	}
}

// header is a .lzma file that declares the given sizes and holds no data.
func header(dictionary uint32, size uint64) []byte {
	h, err := lzma.Properties{LC: 3, PB: 2, DictionarySize: dictionary}.Append(nil)
	if err != nil {
		panic(err)
	}
	h = binary.LittleEndian.AppendUint64(h, size)
	return append(h, 0, 0, 0, 0, 0)
}

func TestLimits(t *testing.T) {
	v := named(t, "mixed.lzma")
	limit := func(data []byte, l lzma.Limits, name string) {
		t.Helper()
		_, err := lzma.Decompress(nil, data, lzma.WithLimits(l))
		var le *lzma.LimitError
		if name == "" {
			if err != nil {
				t.Error(err)
			}
		} else if !errors.As(err, &le) || le.Limit != name {
			t.Errorf("got %v, want %s", err, name)
		}
	}
	limit(header(128<<20+1, 0), lzma.Limits{}, "MaxWindowSize")
	limit(header(128<<20, 0), lzma.Limits{}, "")
	limit(header(0xFFFFFFFF, 0), lzma.Limits{}, "MaxWindowSize")
	// The dictionary is allocated as data needs it, not as declared.
	limit(header(0xFFFFFFFF, 0), lzma.Limits{MaxWindowSize: lzma.Unlimited}, "")
	limit(header(4096, 1<<30+1), lzma.Limits{}, "MaxTotalSize")
	limit(header(4096, 1<<63), lzma.Limits{}, "MaxTotalSize")
	limit(v.packed, lzma.Limits{MaxTotalSize: int64(v.size)}, "")
	limit(v.packed, lzma.Limits{MaxTotalSize: int64(v.size) - 1}, "MaxTotalSize")
	limit(v.packed, lzma.Limits{MaxMemory: 1000}, "MaxMemory")

	for _, v := range vectors(t) {
		if v.size == 0 {
			continue
		}
		opt := lzma.WithLimits(lzma.Limits{MaxTotalSize: int64(v.size / 2)})
		if _, err := v.decompress(nil, v.packed, opt); !errors.Is(err, lzma.ErrLimit) {
			t.Errorf("%s: %v", v.name, err)
		}
		n, err := io.Copy(io.Discard, v.reader(t, bytes.NewReader(v.packed), opt))
		if !errors.Is(err, lzma.ErrLimit) || n > int64(v.size/2) {
			t.Errorf("%s: %d bytes, %v", v.name, n, err)
		}
	}
}

func TestProperties(t *testing.T) {
	for b := range 256 {
		p, err := lzma.ParseProperties([]byte{byte(b), 1, 2, 3, 4})
		if b >= 225 {
			if !errors.Is(err, lzma.ErrFormat) {
				t.Errorf("byte %d accepted", b)
			}
			continue
		}
		back, err := p.Append(nil)
		if err != nil || !bytes.Equal(back, []byte{byte(b), 1, 2, 3, 4}) {
			t.Errorf("byte %d: %v %v", b, back, err)
		}
	}
	if _, err := (lzma.Properties{LC: 9}).Append(nil); err == nil {
		t.Error("lc 9")
	}
	if _, err := lzma.NewRawReader(nil, lzma.Properties{PB: -1}, 0); err == nil {
		t.Error("pb -1")
	}
	for p := range byte(41) {
		n, err := lzma.DictionarySize(p)
		if err != nil || lzma.DictionaryProperty(n) != p {
			t.Errorf("property %d: %d %v", p, n, err)
		}
	}
	if _, err := lzma.DictionarySize(41); !errors.Is(err, lzma.ErrFormat) {
		t.Error(err)
	}
}

type closer struct {
	io.Reader
	closed bool
}

func (c *closer) Close() error { c.closed = true; return nil }

func TestCloseLeavesInputOpen(t *testing.T) {
	for _, v := range vectors(t) {
		c := &closer{Reader: bytes.NewReader(v.packed)}
		z := v.reader(t, c)
		io.Copy(io.Discard, z)
		z.Close()
		if c.closed {
			t.Fatal("the underlying reader was closed")
		}
		z.Reset(bytes.NewReader(v.packed))
		got, err := io.ReadAll(z)
		v.check(t, "Reset after Close", got, err)
	}
}

func fuzzLimits() lzma.ReaderOption {
	return lzma.WithLimits(lzma.Limits{MaxTotalSize: 1 << 22, MaxWindowSize: 1 << 22})
}

func fuzz(f *testing.F, lzma2 bool, decode func(data []byte) ([]byte, error), stream func(r io.Reader) io.Reader) {
	for _, v := range vectors(f) {
		if v.lzma2() == lzma2 {
			f.Add(v.packed[:min(len(v.packed), 4096)])
			f.Add(v.packed)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		whole, err := decode(data)
		pieces, err2 := io.ReadAll(stream(iotest.HalfReader(bytes.NewReader(data))))
		if (err == nil) != (err2 == nil) || err == nil && !bytes.Equal(whole, pieces) {
			t.Fatalf("one call: %d bytes, %v; stream: %d bytes, %v", len(whole), err, len(pieces), err2)
		}
	})
}

func FuzzDecompress(f *testing.F) {
	fuzz(f, false,
		func(data []byte) ([]byte, error) { return lzma.Decompress(nil, data, fuzzLimits()) },
		func(r io.Reader) io.Reader { return lzma.NewReader(r, fuzzLimits()) })
}

func FuzzDecompressLZMA2(f *testing.F) {
	for _, c := range chunkOrders {
		packed, _ := hex.DecodeString(c.packed)
		f.Add(packed)
	}
	fuzz(f, true,
		func(data []byte) ([]byte, error) { return lzma.DecompressLZMA2(nil, data, property, fuzzLimits()) },
		func(r io.Reader) io.Reader {
			z, _ := lzma.NewLZMA2Reader(r, property, fuzzLimits())
			return z
		})
}

func TestUnset(t *testing.T) {
	for _, z := range []decoder{new(lzma.Reader), new(lzma.LZMA2Reader)} {
		if _, err := z.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
			t.Error(err)
		}
		z.Reset(bytes.NewReader(nil))
		if _, err := z.Read(make([]byte, 1)); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Error(err)
		}
	}
	// A header from before Reset is not reported for the next input.
	z := lzma.NewReader(bytes.NewReader(named(t, "mixed.lzma").packed))
	if _, err := z.Header(); err != nil {
		t.Fatal(err)
	}
	z.Reset(bytes.NewReader(nil))
	if _, err := z.Header(); !errors.Is(err, lzma.ErrFormat) {
		t.Error(err)
	}
}
