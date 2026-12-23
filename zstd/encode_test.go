package zstd

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"
)

func noise(n int) []byte {
	rng := rand.New(rand.NewPCG(1, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.Uint32())
	}
	return b
}

// inputs covers the empty, tiny, repetitive, incompressible and
// block-crossing cases.
func inputs(t testing.TB) map[string][]byte {
	sample := testdata(t, "sample.txt")
	return map[string][]byte{
		"empty":    nil,
		"one":      []byte("a"),
		"repeats":  []byte("abcabcabcabcabcabcabc"),
		"run":      make([]byte, 200_000),
		"small":    sample[:1000],
		"record":   testdata(t, "record.json"),
		"sample":   sample,
		"noise":    noise(140_000),
		"boundary": sample[:maxBlockSize+1],
	}
}

func TestRoundTrip(t *testing.T) {
	d := testDictionary(t)
	raw, err := NewDictionary(testdata(t, "sample.txt")[:5000], 9)
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{MinLevel, -5, -1, 0, 1, 2, 3, 4, 5, 7, 9, 11, 12, 13, 15, 16, 18, 19, 22} {
		for name, src := range inputs(t) {
			for i, dict := range []*Dictionary{nil, d, raw} {
				out, err := Compress([]byte("head"), src, level, WithWriterDictionary(dict), WithChecksum())
				if err != nil {
					t.Fatal(err)
				}
				if len(out)-4 > CompressBound(len(src)) {
					t.Fatalf("level %d, %s: %d bytes, over the bound", level, name, len(out)-4)
				}
				got, err := Decompress(nil, out[4:], WithDictionary(dict))
				if err != nil || !bytes.Equal(got, src) {
					t.Fatalf("level %d, %s, dictionary %d: %d bytes, %v", level, name, i, len(got), err)
				}
			}
		}
	}
}

// The tables of some levels keep positions modulo a power of two: content
// longer than that, and history that slides, must still decode, and the same
// however it is written.
func TestPositionsWrap(t *testing.T) {
	sample := testdata(t, "sample.txt")
	var src []byte
	for i := 0; len(src) < 1<<24+1<<22; i++ {
		// Stretches that recur only after some megabytes.
		src = append(src, sample[i*977%len(sample):]...)
		src = append(src, noise(i%7*100_000)...)
	}
	for _, level := range []int{1, 3, 7} {
		for _, log := range []int{17, 0} {
			opts := []WriterOption{WithContentSize(int64(len(src))), WithWindowLog(log)}
			want, err := Compress(nil, src, level, opts...)
			if err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			w, err := NewWriter(&got, level, opts...)
			if err != nil {
				t.Fatal(err)
			}
			for in := src; len(in) > 0; {
				n := min(len(in), 300_007)
				if _, err := w.Write(in[:n]); err != nil {
					t.Fatal(err)
				}
				in = in[n:]
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Errorf("level %d, window log %d: Writer and Compress differ", level, log)
			}
			if out, err := Decompress(nil, want); err != nil || !bytes.Equal(out, src) {
				t.Errorf("level %d, window log %d: %d bytes, %v", level, log, len(out), err)
			}
		}
	}
}

// Long inputs with windows small enough to slide many times.
func TestSmallWindows(t *testing.T) {
	sample := testdata(t, "sample.txt")
	src := bytes.Join([][]byte{sample, noise(3000), sample[5000:], sample[:70_000]}, nil)
	for _, level := range []int{1, 3, 6, 9, 13, 19} {
		for _, log := range []int{10, 14, 17, 18} {
			out, _ := Compress(nil, src, level, WithWindowLog(log))
			h, err := ParseHeader(out)
			if err != nil || h.WindowSize != 1<<log {
				t.Fatal(h.WindowSize, err)
			}
			got, err := Decompress(nil, out)
			if err != nil || !bytes.Equal(got, src) {
				t.Fatalf("level %d, window log %d: %d bytes, %v", level, log, len(got), err)
			}
			if streamed := write(t, src, level, 5000, WithWindowLog(log), WithContentSize(int64(len(src)))); !bytes.Equal(streamed, out) {
				t.Fatalf("level %d, window log %d: Writer and Compress differ", level, log)
			}
			// A Reader goes round its window, with the size stated and without.
			for _, in := range [][]byte{out, write(t, src, level, 5000, WithWindowLog(log))} {
				got, err := io.ReadAll(NewReader(bytes.NewReader(in)))
				if err != nil || !bytes.Equal(got, src) {
					t.Fatalf("level %d, window log %d, Reader: %d bytes, %v", level, log, len(got), err)
				}
			}
		}
	}
}

// write compresses src with a Writer, chunk bytes at a time.
func write(t testing.TB, src []byte, level, chunk int, opts ...WriterOption) []byte {
	t.Helper()
	var out bytes.Buffer
	z, err := NewWriter(&out, level, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for len(src) > 0 {
		n := min(chunk, len(src))
		if _, err := z.Write(src[:n]); err != nil {
			t.Fatal(err)
		}
		src = src[n:]
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestDeterminism(t *testing.T) {
	src := bytes.Repeat(testdata(t, "sample.txt"), 5)
	d := testDictionary(t)
	for _, level := range []int{-2, 1, 3, 7, 13, 19} {
		for _, opts := range [][]WriterOption{nil, {WithWriterDictionary(d)}} {
			first, _ := Compress(nil, src, level, opts...)
			procs := runtime.GOMAXPROCS(1)
			second, _ := Compress(nil, src, level, opts...)
			runtime.GOMAXPROCS(procs)
			if !bytes.Equal(first, second) {
				t.Fatalf("level %d: two runs differ", level)
			}
			sized := append([]WriterOption{WithContentSize(int64(len(src)))}, opts...)
			for _, chunk := range []int{999, maxBlockSize, len(src)} {
				if !bytes.Equal(write(t, src, level, chunk, sized...), first) {
					t.Fatalf("level %d, chunks of %d: Writer and Compress differ", level, chunk)
				}
			}
			if !bytes.Equal(write(t, src, level, 7001, opts...), write(t, src, level, len(src), opts...)) {
				t.Fatalf("level %d: chunking changes the output", level)
			}
		}
	}
}

func TestFlushAndReuse(t *testing.T) {
	src := testdata(t, "sample.txt")
	for _, level := range []int{1, 3, 9, 19} {
		var out bytes.Buffer
		z, _ := NewWriter(&out, level, WithChecksum())
		from := 0
		for _, at := range []int{0, 1, 100, 140_000, 140_001, len(src)} {
			if _, err := z.Write(src[from:at]); err != nil {
				t.Fatal(err)
			}
			from = at
			if err := z.Flush(); err != nil {
				t.Fatal(err)
			}
			r := NewReader(bytes.NewReader(out.Bytes()))
			got := make([]byte, at)
			if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, src[:at]) {
				t.Fatalf("level %d: after the flush at %d: %v", level, at, err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		// An empty frame after another is still a frame.
		first := out.Len()
		z.Reset(&out)
		if err := z.Close(); err != nil || out.Len() == first {
			t.Fatal(err, out.Len())
		}
		r := NewReader(&out)
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, src) || r.Frames() != 2 {
			t.Fatal(len(got), r.Frames(), err)
		}
	}
}

type closeWriter struct {
	bytes.Buffer
	closed bool
}

func (c *closeWriter) Close() error { c.closed = true; return nil }

func TestWriterErrors(t *testing.T) {
	for _, level := range []int{MinLevel - 1, MaxLevel + 1} {
		if _, err := NewWriter(io.Discard, level); err == nil {
			t.Error("level", level)
		}
	}
	for _, log := range []int{-1, 1, 9, 32} {
		if _, err := Compress(nil, nil, 1, WithWindowLog(log)); err == nil {
			t.Error("window log", log)
		}
	}
	if _, err := Compress(nil, []byte("abc"), 1, WithContentSize(4)); !errors.Is(err, ErrContentSize) {
		t.Error(err)
	}
	z, _ := NewWriter(io.Discard, 1, WithContentSize(4))
	if _, err := z.Write([]byte("abcde")); !errors.Is(err, ErrContentSize) {
		t.Error(err)
	}
	if err := z.Close(); !errors.Is(err, ErrContentSize) {
		t.Error(err)
	}
	w := new(closeWriter)
	z, _ = NewWriter(w, 1)
	if err := z.Close(); err != nil || w.closed {
		t.Fatal(err, w.closed)
	}
	if _, err := z.Write([]byte("a")); err == nil {
		t.Error("write after Close")
	}
}

func FuzzRoundTrip(f *testing.F) {
	for _, b := range inputs(f) {
		if len(b) < 1<<14 {
			f.Add(b, int8(3), uint8(0))
			f.Add(b, int8(19), uint8(10))
		}
	}
	f.Fuzz(func(t *testing.T, src []byte, level int8, log uint8) {
		l := int(level) % (MaxLevel + 1)
		var opts []WriterOption
		if log >= 10 && log <= 20 {
			opts = append(opts, WithWindowLog(int(log)))
		}
		out, err := Compress(nil, src, l, opts...)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decompress(nil, out)
		if err != nil || !bytes.Equal(got, src) {
			t.Fatalf("level %d: %d bytes, %v", l, len(got), err)
		}
	})
}
