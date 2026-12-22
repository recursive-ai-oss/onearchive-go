package deflate64

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"strconv"
	"sync"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/flate"
)

func noise(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(r.Uint32())
	}
	return p
}

func inputs() map[string][]byte {
	r := rand.New(rand.NewPCG(3, 4))
	var mixed []byte
	for len(mixed) < 500_000 {
		switch r.IntN(4) {
		case 0:
			mixed = append(mixed, noise(r.IntN(3000), r.Uint64())...)
		case 1:
			mixed = append(mixed, bytes.Repeat([]byte{byte(r.IntN(3))}, r.IntN(90_000))...)
		case 2: // a long repeat from far back
			if n := len(mixed); n > 66_000 {
				from := n - 32_000 - r.IntN(33_535)
				mixed = append(mixed, mixed[from:from+r.IntN(30_000)]...)
			}
		default:
			for range r.IntN(500) {
				mixed = append(mixed, "window of sixty four "[r.IntN(8):]...)
			}
		}
	}
	return map[string][]byte{
		"empty": {}, "one": []byte("x"), "random": noise(200_000, 5), "zeros": make([]byte, 700_000),
		"mixed": mixed, "periodic": bytes.Repeat(noise(60_000, 9), 3), "far": bytes.Repeat(noise(65_535, 2), 5),
	}
}

func TestRoundTrip(t *testing.T) {
	for name, data := range inputs() {
		for level := range BestCompression + 1 {
			packed, err := Compress([]byte("x"), data, level)
			if err != nil {
				t.Fatal(err)
			}
			packed = packed[1:]
			if len(packed) > CompressBound(len(data)) {
				t.Error(name, level, "over the bound:", len(packed))
			}
			got, err := Decompress(nil, packed)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%s level %d: %d bytes of %d, %v", name, level, len(got), len(data), err)
			}
			got, err = io.ReadAll(NewReader(iotest.HalfReader(bytes.NewReader(packed))))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%s level %d streaming: %d bytes of %d, %v", name, level, len(got), len(data), err)
			}
			// A repeat a window back is found, so the copies cost little.
			if level > 0 && (name == "periodic" || name == "far") && len(packed) > len(data)*2/5 {
				t.Error(name, level, "repeats missed:", len(packed), "of", len(data))
			}
			var out bytes.Buffer
			w, err := NewWriter(&out, level)
			if err != nil {
				t.Fatal(err)
			}
			for rest, n := data, int64(1); len(rest) > 0; n = n*3 + 1 {
				m := min(int(n%100_000), len(rest))
				if _, err := w.Write(rest[:m]); err != nil {
					t.Fatal(err)
				}
				rest = rest[m:]
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), packed) {
				t.Fatal(name, level, "a Writer gives other bytes than Compress")
			}
		}
	}
}

// Compress shares its pooled state with the Deflate packages, whose window is
// half the size: neither may leave the other anything.
func TestPoolSharedWithDeflate(t *testing.T) {
	data := inputs()["mixed"]
	var want [10][2][]byte
	var wg sync.WaitGroup
	for level := range 10 {
		want[level][0], _ = Compress(nil, data, level)
		want[level][1], _ = flate.Compress(nil, data, level)
	}
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 20 {
				level := (i + n*3) % 10
				a, _ := Compress(nil, data, level)
				b, _ := flate.Compress(nil, data, level)
				if !bytes.Equal(a, want[level][0]) || !bytes.Equal(b, want[level][1]) {
					t.Error("level", level, "gives other bytes after reuse")
				}
			}
		}()
	}
	wg.Wait()
}

func TestBadLevel(t *testing.T) {
	for _, level := range []int{-1, 10, 12} {
		if _, err := Compress(nil, nil, level); err == nil {
			t.Error(level, "accepted")
		}
		if _, err := NewWriter(io.Discard, level); err == nil {
			t.Error(level, "accepted")
		}
	}
}

type bitWriter struct {
	out []byte
	n   int
}

func (w *bitWriter) bits(v, n int) {
	for i := range n {
		if w.n%8 == 0 {
			w.out = append(w.out, 0)
		}
		w.out[len(w.out)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}

// code writes a Huffman code, most significant bit first.
func (w *bitWriter) code(v, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bits(v>>i&1, 1)
	}
}

// longCodes writes history as stored blocks and then a dynamic block whose
// symbol 285 and distance symbol 31 have codes of 15 bits: with their extra
// bits, 60 in all, more than a decoder can count on holding at once.
func longCodes(history []byte, matches [][2]int) []byte {
	w := &bitWriter{}
	for len(history) > 0 {
		n := min(len(history), 0xFFFF)
		w.bits(0, 3)
		w.n = (w.n + 7) &^ 7
		w.bits(n, 16)
		w.bits(n^0xFFFF, 16)
		for _, c := range history[:n] {
			w.bits(int(c), 8)
		}
		history = history[n:]
	}
	w.bits(1|2<<1, 3)
	w.bits(286-257, 5)
	w.bits(32-1, 5)
	w.bits(19-4, 4)
	// The code length code: symbols 0 to 15 in 4 bits each.
	for _, s := range []int{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15} {
		if s < 16 {
			w.bits(4, 3)
		} else {
			w.bits(0, 3)
		}
	}
	// Literals 0 to 12 take 1 to 13 bits, the end 14, then 'x' and 285 take 15.
	// Distance symbols 0 to 13 take 1 to 14 bits, 30 and 31 take 15.
	var lit [286]int
	var dist [32]int
	for i := range 13 {
		lit[i] = i + 1
	}
	lit[256], lit['x'], lit[285] = 14, 15, 15
	for i := range 14 {
		dist[i] = i + 1
	}
	dist[30], dist[31] = 15, 15
	for _, l := range append(lit[:], dist[:]...) {
		w.code(l, 4)
	}
	const last = 1<<15 - 1 // the last code of a complete code
	for _, m := range matches {
		length, distance := m[0], m[1]
		w.code(last, 15)
		w.bits(length-3, 16)
		if distance < 49153 {
			w.code(last-1, 15)
			w.bits(distance-32769, 14)
		} else {
			w.code(last, 15)
			w.bits(distance-49153, 14)
		}
	}
	w.code(1<<14-2, 14)
	return w.out
}

func TestLongCodes(t *testing.T) {
	history := noise(70_000, 11)
	matches := [][2]int{{3, 32769}, {258, 65536}, {259, 49153}, {65538, 49152}, {1000, 65535}, {3, 40000}, {3, 40000}, {3, 40000}}
	want := bytes.Clone(history)
	for _, m := range matches {
		for range m[0] {
			want = append(want, want[len(want)-m[1]])
		}
	}
	for i := range 40 { // shift the matches against the bit buffer
		packed := longCodes(history, matches[i%len(matches):])
		expect := bytes.Clone(history)
		for _, m := range matches[i%len(matches):] {
			for range m[0] {
				expect = append(expect, expect[len(expect)-m[1]])
			}
		}
		if got, err := Decompress(nil, packed); err != nil || !bytes.Equal(got, expect) {
			t.Fatal(i, len(got), len(expect), err)
		}
	}
	packed := longCodes(history, matches)
	for _, r := range []io.Reader{
		iotest.OneByteReader(bytes.NewReader(packed)),
		iotest.DataErrReader(bytes.NewReader(packed)),
	} {
		if err := iotest.TestReader(NewReader(r), want); err != nil {
			t.Fatal(err)
		}
	}
	for cut := len(packed) - 40; cut < len(packed); cut++ {
		if _, err := Decompress(nil, packed[:cut]); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(cut, err)
		}
	}
	// One byte of history too few.
	if _, err := Decompress(nil, longCodes(history[:65_535], [][2]int{{300, 65536}})); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
}

func TestLimits(t *testing.T) {
	packed, _ := Compress(nil, make([]byte, 40<<20), 6)
	for limit, l := range map[string]Limits{
		"MaxTotalSize":      {MaxTotalSize: 1 << 20},
		"MaxExpansionRatio": {MaxExpansionRatio: 100},
	} {
		var e *LimitError
		if _, err := Decompress(nil, packed, WithLimits(l)); !errors.As(err, &e) || e.Limit != limit {
			t.Error(limit, err)
		}
		if _, err := io.Copy(io.Discard, NewReader(bytes.NewReader(packed), WithLimits(l))); !errors.As(err, &e) || e.Limit != limit {
			t.Error(limit, err)
		}
	}
	// No ratio limit unless asked for.
	if got, err := Decompress(nil, packed); err != nil || len(got) != 40<<20 {
		t.Fatal(err)
	}
}

type closeCounter struct {
	bytes.Buffer
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestCloseLeavesTheStreamOpen(t *testing.T) {
	var c closeCounter
	w, _ := NewWriter(&c, 6)
	io.WriteString(w, "abc")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&c)
	if got, err := io.ReadAll(r); string(got) != "abc" || err != nil {
		t.Fatal(string(got), err)
	}
	if err := r.Close(); err != nil || c.closed != 0 {
		t.Fatal(err, c.closed)
	}
}

func FuzzDecompress(f *testing.F) {
	for _, level := range []int{0, 1, 6, 9} {
		for _, n := range []int{0, 10, 300} {
			packed, _ := Compress(nil, []byte(strconv.Itoa(n)+string(make([]byte, n))), level)
			f.Add(packed)
			f.Add(packed[:len(packed)/2])
		}
	}
	f.Add(longCodes([]byte("abc"), [][2]int{{300, 40000}}))
	f.Add(longCodes(noise(40_000, 1), [][2]int{{65538, 32769}}))
	f.Fuzz(func(t *testing.T, in []byte) {
		limits := WithLimits(Limits{MaxTotalSize: 1 << 21})
		got, err := Decompress(nil, in, limits)
		streamed, err2 := io.ReadAll(NewReader(iotest.HalfReader(bytes.NewReader(in)), limits))
		if (err == nil) != (err2 == nil) || err == nil && !bytes.Equal(got, streamed) {
			t.Fatalf("one call: %d bytes, %v; streaming: %d bytes, %v", len(got), err, len(streamed), err2)
		}
	})
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte(nil), byte(1))
	f.Add([]byte("abababababab"), byte(9))
	f.Add(make([]byte, 70_000), byte(8))
	f.Fuzz(func(t *testing.T, in []byte, level byte) {
		packed, err := Compress(nil, in, int(level%10))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decompress(nil, packed)
		if err != nil || !bytes.Equal(got, in) {
			t.Fatal(len(got), err)
		}
	})
}
