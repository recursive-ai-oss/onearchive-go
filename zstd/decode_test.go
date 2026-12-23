package zstd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"testing"
	"testing/iotest"
)

// The .zst files and records.dict of testdata were written by the zstd tool,
// version 1.5.7, from sample.txt and record.json.

func testdata(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testDictionary(t testing.TB) *Dictionary {
	t.Helper()
	d, err := ParseDictionary(testdata(t, "records.dict"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func skippable(variant int, data string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, skippableMagic+uint32(variant))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(data)))
	return append(b, data...)
}

func TestDecodeToolOutput(t *testing.T) {
	sample := testdata(t, "sample.txt")
	record := testdata(t, "record.json")
	d := testDictionary(t)
	for _, c := range []struct {
		name string
		src  []byte
		want []byte
		opts []ReaderOption
	}{
		{"level 1", testdata(t, "level1.zst"), sample, nil},
		{"level 19", testdata(t, "level19.zst"), sample, nil},
		{"fast", testdata(t, "fast.zst"), sample, nil},
		{"no content size", testdata(t, "streamed.zst"), sample, nil},
		{"small", testdata(t, "small.zst"), sample[:300], nil},
		{"dictionary", testdata(t, "record.zst"), record, []ReaderOption{WithDictionary(d)}},
		{"listed dictionary", testdata(t, "record.zst"), record, []ReaderOption{WithDictionaries(d)}},
		{"frames", bytes.Join([][]byte{testdata(t, "small.zst"), skippable(3, "x"), testdata(t, "level1.zst")}, nil),
			append(append([]byte{}, sample[:300]...), sample...), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Decompress([]byte("head"), c.src, c.opts...)
			if err != nil || !bytes.Equal(got, append([]byte("head"), c.want...)) {
				t.Fatalf("Decompress: %d bytes, %v", len(got), err)
			}
			for _, r := range []io.Reader{bytes.NewReader(c.src), iotest.OneByteReader(bytes.NewReader(c.src))} {
				z := NewReader(r, c.opts...)
				got, err = io.ReadAll(iotest.OneByteReader(z))
				if err != nil || !bytes.Equal(got, c.want) {
					t.Fatalf("Reader: %d bytes, %v", len(got), err)
				}
				if z.InputOffset() != int64(len(c.src)) || z.OutputOffset() != int64(len(c.want)) {
					t.Fatalf("offsets %d, %d", z.InputOffset(), z.OutputOffset())
				}
			}
			var out bytes.Buffer
			z := NewReader(bytes.NewReader(c.src), c.opts...)
			n, err := z.WriteTo(&out)
			if err != nil || n != int64(len(c.want)) || !bytes.Equal(out.Bytes(), c.want) {
				t.Fatalf("WriteTo: %d bytes, %v", n, err)
			}
		})
	}
}

func TestDecodeTruncated(t *testing.T) {
	d := testDictionary(t)
	for _, name := range []string{"small.zst", "record.zst"} {
		src := testdata(t, name)
		for n := range len(src) {
			_, err := Decompress(nil, src[:n], WithDictionary(d))
			if !errors.Is(err, ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s cut to %d: %v", name, n, err)
			}
			_, err = io.ReadAll(NewReader(bytes.NewReader(src[:n]), WithDictionary(d)))
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s cut to %d, Reader: %v", name, n, err)
			}
		}
	}
}

// Every single-bit error is either refused or decodes; none may panic.
func TestDecodeDamaged(t *testing.T) {
	d := testDictionary(t)
	for _, name := range []string{"small.zst", "record.zst", "level19.zst"} {
		src := testdata(t, name)
		step := 1 + len(src)/600
		for i := 0; i < len(src); i += step {
			for bit := range 8 {
				src[i] ^= 1 << bit
				_, _ = Decompress(nil, src, WithDictionary(d))
				_, _ = io.Copy(io.Discard, NewReader(bytes.NewReader(src), WithDictionary(d)))
				src[i] ^= 1 << bit
			}
		}
	}
	dict := testdata(t, "records.dict")
	frame := testdata(t, "record.zst")
	for i := 0; i < 400 && i < len(dict); i++ {
		for bit := range 8 {
			dict[i] ^= 1 << bit
			if d, err := ParseDictionary(dict); err == nil {
				_, _ = Decompress(nil, frame, WithDictionaries(d), WithDictionary(d))
			}
			dict[i] ^= 1 << bit
		}
	}
}

func TestLimits(t *testing.T) {
	sample := testdata(t, "level1.zst")
	streamed := testdata(t, "streamed.zst")
	for _, c := range []struct {
		name  string
		src   []byte
		limit string
		opts  []ReaderOption
	}{
		{"total, declared", sample, "MaxTotalSize", []ReaderOption{WithLimits(Limits{MaxTotalSize: 1000})}},
		{"total, undeclared", streamed, "MaxTotalSize", []ReaderOption{WithLimits(Limits{MaxTotalSize: 1000})}},
		{"total of two frames", append(append([]byte{}, sample...), sample...), "MaxTotalSize",
			[]ReaderOption{WithLimits(Limits{MaxTotalSize: 200000})}},
		{"window", streamed, "MaxWindowSize", []ReaderOption{WithLimits(Limits{MaxWindowSize: 1024})}},
		// A window of 3.75 TiB.
		{"window, default", []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0xff}, "MaxWindowSize", nil},
		{"skippable", skippable(0, "12345"), "MaxSkippableSize",
			[]ReaderOption{WithSkippableHandler(func(int, []byte) error { return nil }), WithMaxSkippableSize(4)}},
	} {
		_, err := Decompress(nil, c.src, c.opts...)
		_, rerr := io.ReadAll(NewReader(bytes.NewReader(c.src), c.opts...))
		for _, err := range []error{err, rerr} {
			var l *LimitError
			if !errors.As(err, &l) || l.Limit != c.limit {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
	// Without a handler a skippable frame is not held, so no size applies.
	if _, err := Decompress(nil, skippable(0, "12345"), WithMaxSkippableSize(4)); err != nil {
		t.Error(err)
	}
}

// A frame written as a stream does not state its size: Decompress reads the block
// headers to reserve the output once.
func TestDecompressUnstatedSize(t *testing.T) {
	src := bytes.Repeat([]byte("a line that comes again and again\n"), 20000)
	var b bytes.Buffer
	w, err := NewWriter(&b, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if h, err := ParseHeader(b.Bytes()); err != nil || h.ContentSize >= 0 {
		t.Fatal(h.ContentSize, err)
	}
	// Two frames, so that the second reserves behind the first.
	twice := append(bytes.Clone(b.Bytes()), b.Bytes()...)
	got, err := Decompress(nil, twice)
	if err != nil || !bytes.Equal(got, append(bytes.Clone(src), src...)) {
		t.Fatal(len(got), err)
	}
	// What the headers suggest does not pass the output limit.
	var l *LimitError
	if _, err := Decompress(nil, b.Bytes(), WithLimits(Limits{MaxTotalSize: 1000})); !errors.As(err, &l) {
		t.Error(err)
	}
}

func TestChecksum(t *testing.T) {
	src := testdata(t, "small.zst")
	src[len(src)-1] ^= 1
	if _, err := Decompress(nil, src); !errors.Is(err, ErrChecksum) {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(NewReader(bytes.NewReader(src))); !errors.Is(err, ErrChecksum) {
		t.Fatal(err)
	}
	if _, err := Decompress(nil, src, WithoutChecksum()); err != nil {
		t.Fatal(err)
	}
}

func TestMissingDictionary(t *testing.T) {
	_, err := Decompress(nil, testdata(t, "record.zst"))
	var d *DictionaryError
	if !errors.As(err, &d) || d.ID != 40000 || !errors.Is(err, ErrDictionary) {
		t.Fatal(err)
	}
	dict := testdata(t, "records.dict")
	binary.LittleEndian.PutUint32(dict[4:], 0)
	if _, err := ParseDictionary(dict); !errors.Is(err, ErrFormat) {
		t.Fatalf("id 0: %v", err)
	}
}

type closeCounter struct {
	io.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestReaderCloseAndReset(t *testing.T) {
	src := testdata(t, "small.zst")
	r := &closeCounter{Reader: bytes.NewReader(src)}
	z := NewReader(r)
	if _, err := z.Read(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil || r.closed != 0 {
		t.Fatal(err, r.closed)
	}
	if _, err := z.Read(make([]byte, 10)); err == nil {
		t.Fatal("read after Close")
	}
	z.Reset(bytes.NewReader(src))
	if got, err := io.ReadAll(z); err != nil || len(got) != 300 {
		t.Fatal(len(got), err)
	}
}

func fuzzSeeds(f *testing.F) {
	for _, name := range []string{"small.zst", "record.zst", "level1.zst", "level19.zst"} {
		f.Add(testdata(f, name))
	}
	f.Add(skippable(1, "seed"))
}

func FuzzDecompress(f *testing.F) {
	fuzzSeeds(f)
	d := testDictionary(f)
	opts := []ReaderOption{WithDictionary(d), WithLimits(Limits{MaxTotalSize: 1 << 22, MaxWindowSize: 1 << 20})}
	f.Fuzz(func(t *testing.T, src []byte) {
		a, aerr := Decompress(nil, src, opts...)
		var b bytes.Buffer
		_, berr := io.Copy(&b, NewReader(bytes.NewReader(src), opts...))
		if (aerr == nil) != (berr == nil) {
			t.Fatalf("Decompress: %v; Reader: %v", aerr, berr)
		}
		if aerr == nil && !bytes.Equal(a, b.Bytes()) {
			t.Fatalf("Decompress and Reader differ: %d and %d bytes", len(a), b.Len())
		}
	})
}

func FuzzParseHeader(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := ParseHeader(b)
		if err == nil && (h.Length > len(b) || h.Length < 6) {
			t.Fatalf("length %d of %d", h.Length, len(b))
		}
	})
}

func FuzzParseDictionary(f *testing.F) {
	f.Add(testdata(f, "records.dict"))
	frame := testdata(f, "record.zst")
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := ParseDictionary(b); err == nil {
			_, _ = Decompress(nil, frame, WithDictionaries(d), WithDictionary(d), WithLimits(Limits{MaxTotalSize: 1 << 20}))
		}
	})
}
