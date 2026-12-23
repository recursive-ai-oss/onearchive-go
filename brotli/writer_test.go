package brotli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
)

// samples are inputs of the shapes that exercise different parts of an encoder.
func samples(t testing.TB) map[string][]byte {
	text := testFile(t, "words.txt")
	rng := rand.New(rand.NewPCG(1, 2))
	random := make([]byte, 100_000)
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	long := bytes.Repeat(text, 3)
	for range 150_000 {
		long = append(long, "aaaabcd "[rng.IntN(8)])
	}
	for i := range 3000 {
		long = fmt.Appendf(long, "<item id=\"%d\">The Information Of %d</item>\n", i, rng.IntN(1000))
	}
	return map[string][]byte{
		"empty": {}, "a": []byte("a"), "abc": []byte("abcabcabcabc"), "text": text,
		"random": random, "zeros": make([]byte, 300_000), "long": long,
	}
}

func TestCompressRoundTrip(t *testing.T) {
	for name, data := range samples(t) {
		for q := MinQuality; q <= MaxQuality; q++ {
			out, err := Compress(nil, data, q)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Decompress(nil, out)
			if err != nil || !bytes.Equal(back, data) {
				t.Fatalf("%s at quality %d: %d bytes back, %v", name, q, len(back), err)
			}
			if len(out) > CompressBound(len(data)) {
				t.Errorf("%s at quality %d: %d bytes, over the bound", name, q, len(out))
			}
			t.Logf("%-7s q%-2d %7d -> %d", name, q, len(data), len(out))
		}
	}
}

// write compresses data through a Writer, chunk bytes a call.
func write(t *testing.T, z *Writer, data []byte, chunk int) []byte {
	t.Helper()
	var out bytes.Buffer
	z.Reset(&out)
	for len(data) > 0 {
		n := min(chunk, len(data))
		if _, err := z.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// The output depends on the input and options only: not on how it is written,
// whether the buffer slid, or what a reused encoder did before.
func TestDeterminism(t *testing.T) {
	data := samples(t)["long"]
	for _, c := range []struct{ quality, window int }{
		{0, 16}, {1, 22}, {3, 10}, {4, 18}, {5, 17}, {9, 20}, {10, 16}, {11, 18},
	} {
		opt := WithWindowBits(c.window)
		want, err := Compress(nil, data, c.quality, opt)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := Decompress(nil, want); err != nil || !bytes.Equal(back, data) {
			t.Fatalf("q%d w%d: %v", c.quality, c.window, err)
		}
		z, err := NewWriter(nil, c.quality, opt)
		if err != nil {
			t.Fatal(err)
		}
		for _, chunk := range []int{9973, len(data)} {
			if got := write(t, z, data, chunk); !bytes.Equal(got, want) {
				t.Errorf("q%d w%d in chunks of %d: %d bytes, Compress gives %d", c.quality, c.window, chunk, len(got), len(want))
			}
		}
	}
}

// Blocks of 1 MiB, the window sliding between them, and match finder table
// values being lowered before they overflow change nothing.
func TestLargeBlocks(t *testing.T) {
	data := bytes.Repeat(samples(t)["long"], 4)[:1_200_000]
	for _, q := range []int{5, 8, 10} {
		want, _ := Compress(nil, data, q, WithWindowBits(16))
		if back, err := Decompress(nil, want); err != nil || !bytes.Equal(back, data) {
			t.Fatalf("q%d: %v", q, err)
		}
		z, _ := NewWriter(nil, q, WithWindowBits(16))
		rebaseCheck(t, z, data, want)
	}
}

// rebaseCheck writes data with z, its tables close to their limit, and wants
// the same output as from a fresh encoder.
func rebaseCheck(t *testing.T, z *Writer, data, want []byte) {
	t.Helper()
	var out bytes.Buffer
	z.Reset(&out)
	off := &z.e.chain.off
	if z.e.params.passes > 0 {
		off = &z.e.tree.off
	} else if z.e.params.rowBits > 0 {
		off = &z.e.rows.off
	}
	*off = rebaseAt - 100_000
	for p := data; len(p) > 0; p = p[min(len(p), 50_000):] {
		z.Write(p[:min(len(p), 50_000)])
	}
	if *off >= rebaseAt-100_000 {
		t.Fatalf("q%d: no rebase", z.quality)
	}
	z.Close()
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("q%d: a rebase changed the output", z.quality)
	}
}

func TestRebase(t *testing.T) {
	data := samples(t)["long"]
	for _, q := range []int{0, 1, 3, 4} {
		want, _ := Compress(nil, data, q, WithWindowBits(16))
		z, _ := NewWriter(nil, q, WithWindowBits(16))
		rebaseCheck(t, z, data, want)
	}
}

func TestFlush(t *testing.T) {
	data := samples(t)["text"]
	for q := MinQuality; q <= MaxQuality; q++ {
		var out bytes.Buffer
		z, _ := NewWriter(&out, q)
		done := 0
		for _, upTo := range []int{0, 1, 1, 100, 400, 401, 5000, len(data)} {
			z.Write(data[done:upTo])
			done = upTo
			if err := z.Flush(); err != nil {
				t.Fatal(err)
			}
			n := out.Len()
			if z.Flush(); out.Len() != n {
				t.Fatalf("q%d: a second Flush wrote", q)
			}
			// An empty last meta-block completes what has been flushed.
			got, err := Decompress(nil, append(bytes.Clone(out.Bytes()), 3))
			if err != nil || !bytes.Equal(got, data[:done]) {
				t.Fatalf("q%d flushed at %d: %d bytes, %v", q, done, len(got), err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := Decompress(nil, out.Bytes()); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("q%d: %v", q, err)
		}
	}
}

func TestWindowBits(t *testing.T) {
	data := samples(t)["text"]
	for w := MinWindowBits; w <= MaxWindowBits; w++ {
		for _, q := range []int{1, 5, 11} {
			out, err := Compress(nil, data, q, WithWindowBits(w))
			if err != nil {
				t.Fatal(err)
			}
			window := int64(1)<<w - 16
			if got, err := Decompress(nil, out, WithLimits(Limits{MaxWindowSize: window})); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("w%d q%d: %v", w, q, err)
			}
			if _, err := Decompress(nil, out, WithLimits(Limits{MaxWindowSize: window - 1})); !errors.Is(err, ErrLimit) {
				t.Fatalf("w%d q%d under: %v", w, q, err)
			}
		}
	}
	// A size hint lowers the window to what the input needs, no further.
	for _, c := range []struct {
		hint   int64
		window int
	}{{0, 22}, {1, 10}, {512, 10}, {513, 11}, {1 << 20, 21}, {1 << 40, 22}} {
		z, _ := NewWriter(nil, 5, WithSizeHint(c.hint))
		if z.e.wbits != c.window {
			t.Errorf("hint %d: window %d, want %d", c.hint, z.e.wbits, c.window)
		}
	}
}

func TestModes(t *testing.T) {
	data := samples(t)["text"]
	for _, m := range []Mode{ModeGeneric, ModeText, ModeFont} {
		for _, q := range []int{2, 5, 11} {
			out, err := Compress(nil, data, q, WithMode(m))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Decompress(nil, out); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("mode %d q%d: %v", m, q, err)
			}
		}
	}
}

func TestInvalidOptions(t *testing.T) {
	for _, c := range []struct {
		quality int
		opt     WriterOption
	}{
		{-1, nil}, {12, nil}, {5, WithWindowBits(9)}, {5, WithWindowBits(25)}, {5, WithMode(3)},
	} {
		var opts []WriterOption
		if c.opt != nil {
			opts = []WriterOption{c.opt}
		}
		if out, err := Compress([]byte("x"), []byte("abc"), c.quality, opts...); err == nil || string(out) != "x" {
			t.Errorf("Compress: %q, %v", out, err)
		}
		if _, err := NewWriter(io.Discard, c.quality, opts...); err == nil {
			t.Error("NewWriter accepted it")
		}
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

type closeWriter struct {
	bytes.Buffer
	closed bool
}

func (w *closeWriter) Close() error { w.closed = true; return nil }

func TestWriterCloseAndErrors(t *testing.T) {
	var out closeWriter
	z, _ := NewWriter(&out, 5)
	if err := z.Close(); err != nil || out.closed || out.Len() == 0 {
		t.Fatalf("Close: %v, closed %v, %d bytes", err, out.closed, out.Len())
	}
	if err := z.Close(); err != nil {
		t.Fatal("second Close:", err)
	}
	if _, err := z.Write([]byte("x")); err == nil {
		t.Error("Write after Close")
	}
	if err := z.Flush(); err == nil {
		t.Error("Flush after Close")
	}
	broken := errors.New("broken")
	z.Reset(brokenWriter{broken})
	z.Write([]byte("abc"))
	for _, err := range []error{z.Flush(), z.Flush(), z.Close()} {
		if err != broken {
			t.Error(err)
		}
	}
}

func FuzzCompress(f *testing.F) {
	for name, data := range samples(f) {
		if len(data) < 50_000 {
			f.Add(data, uint8(len(name)), uint8(22), uint16(100))
		}
	}
	f.Add([]byte("The Information <div class=\"content\"> THE END of the World."), uint8(11), uint8(10), uint16(7))
	f.Fuzz(func(t *testing.T, data []byte, quality, window uint8, flushAt uint16) {
		q := int(quality) % (MaxQuality + 1)
		opt := WithWindowBits(MinWindowBits + int(window)%(MaxWindowBits-MinWindowBits+1))
		out, err := Compress(nil, data, q, opt)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decompress(nil, out); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("q%d: %d bytes of %d, %v", q, len(got), len(data), err)
		}
		var flushed bytes.Buffer
		z, _ := NewWriter(&flushed, q, opt)
		n := min(int(flushAt), len(data))
		z.Write(data[:n])
		z.Flush()
		z.Write(data[n:])
		z.Close()
		if got, err := Decompress(nil, flushed.Bytes()); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("q%d flushed: %v", q, err)
		}
	})
}

// Compress and Decompress share pools and tables between goroutines.
func TestConcurrent(t *testing.T) {
	data := samples(t)["text"]
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, q := range []int{i % 4, 11 - i%4} {
				out, err := Compress(nil, data, q)
				if err != nil {
					t.Error(err)
				}
				if got, err := Decompress(nil, out); err != nil || !bytes.Equal(got, data) {
					t.Errorf("q%d: %v", q, err)
				}
			}
		}()
	}
	wg.Wait()
}
