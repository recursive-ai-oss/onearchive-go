package lzma_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
)

// sample is text-like data with runs, noise and repeats at many distances.
func sample(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	words := []string{"alpha ", "bravo ", "charlie ", "delta ", "echo ", "\n"}
	var b []byte
	for len(b) < n {
		switch k := r.IntN(100); {
		case k < 70:
			b = append(b, words[r.IntN(len(words))]...)
		case k < 80:
			for range r.IntN(40) {
				b = append(b, byte(r.Uint32()))
			}
		case k < 90 && len(b) > 0:
			from := r.IntN(len(b))
			b = append(b, b[from:min(len(b), from+r.IntN(600))]...)
		default:
			b = append(b, bytes.Repeat([]byte{byte(k)}, r.IntN(300))...)
		}
	}
	return b[:n]
}

func noise(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func inChunks(t testing.TB, w io.Writer, data []byte, n int) {
	t.Helper()
	for len(data) > 0 {
		k := min(n, len(data))
		if _, err := w.Write(data[:k]); err != nil {
			t.Fatal(err)
		}
		data = data[k:]
	}
}

// roundTrip compresses data both ways, at once and through writers, checks that
// the pieces make no difference and that it all decodes.
func roundTrip(t testing.TB, data []byte, preset, piece int, opts ...lzma.WriterOption) {
	t.Helper()
	limits := lzma.WithLimits(lzma.Limits{MaxWindowSize: lzma.Unlimited})

	file, err := lzma.Compress(nil, data, preset, opts...)
	if err != nil {
		t.Fatal(err)
	}
	got, err := lzma.Decompress(nil, file, limits)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("preset %d, %d bytes: %d back, %v", preset, len(data), len(got), err)
	}
	var b bytes.Buffer
	z, err := lzma.NewWriter(&b, preset, append(opts, lzma.WithContentSize(int64(len(data))))...)
	if err != nil {
		t.Fatal(err)
	}
	inChunks(t, z, data, piece)
	if err := z.Close(); err != nil || !bytes.Equal(b.Bytes(), file) {
		t.Fatalf("preset %d, %d bytes: the writer differs from Compress: %v", preset, len(data), err)
	}

	raw, props, err := lzma.CompressRaw(nil, data, preset, append(opts, lzma.WithEndMarker())...)
	if err != nil {
		t.Fatal(err)
	}
	got, err = lzma.DecompressRaw(nil, raw, props, -1, limits)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("raw, preset %d: %v", preset, err)
	}

	chunks, property, err := lzma.CompressLZMA2(nil, data, preset, opts...)
	if err != nil {
		t.Fatal(err)
	}
	got, err = lzma.DecompressLZMA2(nil, chunks, property, limits)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("lzma2, preset %d, %d bytes: %d back, %v", preset, len(data), len(got), err)
	}
	if bound := len(data) + 3*(len(data)>>16+1) + 1; len(chunks) > bound {
		t.Errorf("lzma2: %d bytes for %d", len(chunks), len(data))
	}
	b.Reset()
	z2, err := lzma.NewLZMA2Writer(&b, preset, opts...)
	if err != nil {
		t.Fatal(err)
	}
	inChunks(t, z2, data, piece)
	if err := z2.Close(); err != nil || !bytes.Equal(b.Bytes(), chunks) || z2.Property() != property {
		t.Fatalf("lzma2, preset %d, %d bytes: the writer differs from CompressLZMA2: %v", preset, len(data), err)
	}
}

func TestRoundTrip(t *testing.T) {
	for preset := range 10 {
		for i, data := range [][]byte{nil, []byte("a"), []byte("abababababab"), sample(30000, 1), noise(5000, 1), make([]byte, 70000)} {
			roundTrip(t, data, preset, 1+i*997)
		}
	}
}

// Data far larger than the dictionary makes the window slide, and data larger
// than a chunk closes chunks both ways: compressed and stored.
// The fastest presets at their shallowest and with the smallest window, which
// moves many times, on short data too: matches end at every distance from the
// end.
func TestRoundTripShallow(t *testing.T) {
	data := sample(400_000, 9)
	for preset := range 2 {
		for _, depth := range []int{1, 4} {
			roundTrip(t, data, preset, 70_000, lzma.WithDictionarySize(4096), lzma.WithDepth(depth))
		}
		for n := range 40 {
			roundTrip(t, data[:n], preset, 7)
			roundTrip(t, bytes.Repeat([]byte("abc"), 40)[:n], preset, 7)
		}
	}
}

func TestRoundTripLong(t *testing.T) {
	data := append(sample(300000, 2), noise(200000, 2)...)
	data = append(data, make([]byte, 5<<19)...)
	data = append(data, sample(200000, 3)...)
	for _, preset := range []int{1, 5} {
		roundTrip(t, data, preset, 70001, lzma.WithDictionarySize(4096))
		roundTrip(t, data, preset, 1<<20)
	}
}

func TestRoundTripOptions(t *testing.T) {
	data := append(sample(30000, 4), noise(6000, 4)...)
	finders := []lzma.MatchFinder{lzma.HashChain3, lzma.HashChain4, lzma.BinaryTree2, lzma.BinaryTree3, lzma.BinaryTree4}
	for _, mf := range finders {
		for _, mode := range []lzma.Mode{lzma.ModeFast, lzma.ModeNormal} {
			roundTrip(t, data, 6, 4097, lzma.WithMatchFinder(mf), lzma.WithMode(mode))
			roundTrip(t, data, 6, 1<<17, lzma.WithMatchFinder(mf), lzma.WithMode(mode),
				lzma.WithNiceLength(4), lzma.WithDepth(1), lzma.WithDictionarySize(5000))
		}
	}
	for _, p := range [][3]int{{0, 0, 0}, {4, 0, 4}, {0, 4, 1}, {2, 2, 3}} {
		roundTrip(t, data[:20000], 4, 333, lzma.WithProperties(p[0], p[1], p[2]))
	}
	roundTrip(t, data, 9, 1<<16, lzma.WithExtreme())
	roundTrip(t, data, 0, 1<<16, lzma.WithExtreme(), lzma.WithNiceLength(273))
}

func TestFlush(t *testing.T) {
	data := append(sample(200000, 5), noise(100000, 5)...)
	for _, preset := range []int{1, 6} {
		for _, step := range []int{1, 3, 1000, 65536, 99999} {
			var b bytes.Buffer
			z, err := lzma.NewLZMA2Writer(&b, preset)
			if err != nil {
				t.Fatal(err)
			}
			for at, flushes := 0, 0; at < len(data); flushes++ {
				k := min(step, len(data)-at)
				// Small steps only near the start: each flush costs a chunk.
				if flushes == 300 {
					k = len(data) - at
				}
				inChunks(t, z, data[at:at+k], 4099)
				at += k
				if err := z.Flush(); err != nil {
					t.Fatal(err)
				}
				if flushes%37 == 0 || at == len(data) {
					got, err := lzma.DecompressLZMA2(nil, append(bytes.Clone(b.Bytes()), 0), z.Property())
					if err != nil || !bytes.Equal(got, data[:at]) {
						t.Fatalf("preset %d, step %d: %d of %d, %v", preset, step, len(got), at, err)
					}
				}
			}
		}
	}
}

func TestJobs(t *testing.T) {
	data := sample(1<<20+123, 6)
	var first []byte
	for _, procs := range []int{1, 3, 8} {
		old := runtime.GOMAXPROCS(procs)
		chunks, property, err := lzma.CompressLZMA2(nil, data, 4, lzma.WithJobSize(100000))
		var b bytes.Buffer
		z, err2 := lzma.NewLZMA2Writer(&b, 4, lzma.WithJobSize(100000))
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		inChunks(t, z, data, 33333)
		err = z.Close()
		runtime.GOMAXPROCS(old)
		if err != nil || !bytes.Equal(b.Bytes(), chunks) || property != z.Property() {
			t.Fatalf("%d procs: writer and CompressLZMA2 differ: %v", procs, err)
		}
		if first == nil {
			first = chunks
		}
		if !bytes.Equal(first, chunks) {
			t.Fatalf("%d procs: other bytes", procs)
		}
		got, err := lzma.DecompressLZMA2(nil, chunks, property)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(err)
		}
	}
}

func TestReuse(t *testing.T) {
	var b bytes.Buffer
	z, err := lzma.NewWriter(&b, 6)
	if err != nil {
		t.Fatal(err)
	}
	var want []byte
	for i := range 4 {
		data := sample(100000, uint64(7+i%2))
		b.Reset()
		z.Reset(&b)
		inChunks(t, z, data, 5000)
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal("second Close:", err)
		}
		if _, err := z.Write([]byte("x")); !errors.Is(err, fs.ErrClosed) {
			t.Fatal("Write after Close:", err)
		}
		if i == 0 {
			want = bytes.Clone(b.Bytes())
		} else if i == 2 && !bytes.Equal(want, b.Bytes()) {
			t.Fatal("a reused writer writes other bytes")
		}
		if size := binary.LittleEndian.Uint64(b.Bytes()[5:]); size != 1<<64-1 {
			t.Fatal("a size was declared:", size)
		}
		got, err := lzma.Decompress(nil, b.Bytes())
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(err)
		}
	}
}

func TestDeclaredSize(t *testing.T) {
	for _, n := range []int{4, 6} {
		z, err := lzma.NewWriter(io.Discard, 6, lzma.WithContentSize(int64(n)))
		if err != nil {
			t.Fatal(err)
		}
		_, err = z.Write([]byte("hello"))
		if err == nil {
			err = z.Close()
		}
		if !errors.Is(err, lzma.ErrContentSize) {
			t.Error(n, err)
		}
		if _, err := lzma.Compress(nil, []byte("hello"), 6, lzma.WithContentSize(int64(n))); !errors.Is(err, lzma.ErrContentSize) {
			t.Error(n, err)
		}
	}
}

type failing struct{ after int }

func (f *failing) Write(p []byte) (int, error) {
	if f.after -= len(p); f.after < 0 {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

func (f *failing) Close() error { panic("closed") }

func TestWriterErrors(t *testing.T) {
	data := noise(400000, 8)
	for _, after := range []int{0, 50000} {
		z, _ := lzma.NewWriter(&failing{after}, 1)
		_, err := z.Write(data)
		if err == nil {
			err = z.Close()
		}
		if !errors.Is(err, io.ErrShortWrite) || !errors.Is(z.Close(), io.ErrShortWrite) {
			t.Error(err)
		}
		for _, opts := range [][]lzma.WriterOption{nil, {lzma.WithJobSize(1 << 16)}} {
			z2, _ := lzma.NewLZMA2Writer(&failing{after}, 1, opts...)
			_, err = z2.Write(data)
			if err == nil {
				err = z2.Close()
			}
			if !errors.Is(err, io.ErrShortWrite) {
				t.Error(err)
			}
		}
	}
	// The underlying writer is never closed: failing.Close panics.
	z, _ := lzma.NewWriter(&failing{1 << 20}, 1)
	z.Close()
}

func TestBadOptions(t *testing.T) {
	for i, o := range []lzma.WriterOption{
		lzma.WithDictionarySize(4095), lzma.WithDictionarySize(768<<20 + 1),
		lzma.WithProperties(9, 0, 0), lzma.WithProperties(-1, 0, 0), lzma.WithProperties(0, 5, 0),
		lzma.WithProperties(0, 0, -1), lzma.WithMatchFinder(99), lzma.WithNiceLength(1),
		lzma.WithNiceLength(274), lzma.WithDepth(-1), lzma.WithContentSize(-1), lzma.WithJobSize(100),
	} {
		if _, err := lzma.ResolveSettings(6, o); err == nil {
			t.Error("option", i)
		}
	}
	for _, preset := range []int{-1, 10} {
		if _, err := lzma.NewWriter(io.Discard, preset); err == nil {
			t.Error("preset", preset)
		}
	}
	if _, _, err := lzma.CompressLZMA2(nil, nil, 6, lzma.WithProperties(3, 2, 2)); err == nil {
		t.Error("lc + lp of 5 in LZMA2")
	}
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte(nil), 0, 1)
	f.Add(sample(5000, 9), 1, 100)
	f.Add(sample(5000, 10), 6, 1<<16)
	f.Add(noise(300, 9), 9, 7)
	f.Fuzz(func(t *testing.T, data []byte, preset, piece int) {
		if len(data) > 1<<16 {
			return
		}
		roundTrip(t, data, int(uint(preset)%10), 1+int(uint(piece)%70000))
	})
}
