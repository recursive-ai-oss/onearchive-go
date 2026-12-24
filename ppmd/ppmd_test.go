package ppmd

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"testing"
	"testing/iotest"
)

// sample returns n bytes of skewed data with repeats, from a fixed seed.
func sample(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, 0, n)
	for len(b) < n {
		switch r.IntN(5) {
		case 0:
			b = append(b, byte(r.IntN(256)))
		case 1:
			if len(b) > 100 {
				at := r.IntN(len(b) - 60)
				b = append(b, b[at:at+r.IntN(60)]...)
			}
		case 2:
			for range r.IntN(40) {
				b = append(b, 'z')
			}
		default:
			b = append(b, byte('a'+r.IntN(1+r.IntN(20))))
		}
	}
	return b[:n]
}

// Small memories fill many times over, which runs the allocator, the restart and
// the cut-off paths.
var testParams = []Params{
	{},
	{Variant: VariantI},
	{Order: 2, Memory: MinMemoryH},
	{Order: 64, Memory: MinMemoryH},
	{Order: 16, Memory: 64 << 10},
	{Order: 32, Memory: 100_001},
	{Variant: VariantI, Order: 2, Memory: MinMemoryI},
	{Variant: VariantI, Order: 16, Memory: MinMemoryI},
	{Variant: VariantI, Order: 16, Memory: MinMemoryI, Restore: CutOff},
	{Variant: VariantI, Order: 4, Memory: 100_001, Restore: CutOff},
	{Variant: VariantI, Order: 12, Memory: 1 << 20, Restore: CutOff},
}

func TestRoundTrip(t *testing.T) {
	inputs := [][]byte{nil, []byte("a"), make([]byte, 50_000), sample(70_000, 1)}
	noise := make([]byte, 40_000)
	rand.NewChaCha8([32]byte{}).Read(noise)
	inputs = append(inputs, noise)
	for _, p := range testParams {
		for i, in := range inputs {
			for _, marker := range []bool{false, true} {
				packed, err := Compress(nil, in, p, WithEndMarker(marker))
				if err != nil {
					t.Fatal(err)
				}
				size := int64(len(in))
				if marker {
					size = -1
				}
				out, err := Decompress(nil, packed, p, size)
				if err != nil || !bytes.Equal(out, in) {
					t.Fatalf("%+v input %d marker %v: %d bytes, %v", p, i, marker, len(out), err)
				}
			}
		}
	}
}

// The output does not depend on how the content is cut, and a reused writer or
// reader gives what a new one does.
func TestStreaming(t *testing.T) {
	in := sample(120_000, 2)
	var w *Writer
	var r *Reader
	for _, p := range testParams {
		want, _ := Compress(nil, in, p)
		size := int64(len(in))
		var got bytes.Buffer
		if w == nil {
			w, _ = NewWriter(&got, p)
			r, _ = NewReader(nil, p, size)
		} else if err := w.ResetParams(&got, p); err != nil {
			t.Fatal(err)
		}
		for rest, n := in, 1; len(rest) > 0; n = n*3 + 1 {
			n := min(n, len(rest))
			if _, err := w.Write(rest[:n]); err != nil {
				t.Fatal(err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
		if err := w.Close(); err != nil || !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("%+v: streamed %d bytes, one call %d, %v", p, got.Len(), len(want), err)
		}
		if err := r.ResetParams(iotest.OneByteReader(bytes.NewReader(want)), p, size); err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(out, in) {
			t.Fatalf("%+v: read %d bytes, %v", p, len(out), err)
		}
	}
}

func TestTruncated(t *testing.T) {
	in := sample(5000, 3)
	for _, p := range []Params{{}, {Variant: VariantI}} {
		for _, size := range []int64{-1, int64(len(in))} {
			packed, _ := Compress(nil, in, p, WithEndMarker(size < 0))
			for _, cut := range []int{0, 1, 4, len(packed) / 2, len(packed) - 1} {
				dst, err := Decompress([]byte("x"), packed[:cut], p, size)
				if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, ErrFormat) || string(dst) != "x" {
					t.Errorf("%v size %d cut %d: %v", p.Variant, size, cut, err)
				}
				r, _ := NewReader(bytes.NewReader(packed[:cut]), p, size)
				if _, err := io.ReadAll(r); !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("%v size %d cut %d: reader: %v", p.Variant, size, cut, err)
				}
			}
		}
	}
}

// An error of the underlying reader or writer is passed on as it is.
func TestIOErrors(t *testing.T) {
	broken := errors.New("broken")
	r, _ := NewReader(iotest.ErrReader(broken), Params{}, 10)
	if _, err := r.Read(make([]byte, 10)); err != broken {
		t.Error(err)
	}
	w, _ := NewWriter(failingWriter{broken}, Params{})
	w.Write([]byte("abc"))
	if err := w.Close(); err != broken {
		t.Error(err)
	}
	if _, err := w.Write(nil); !errors.Is(err, fs.ErrClosed) {
		t.Error(err)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

type closeCounter struct {
	bytes.Buffer
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestCloseLeavesCallersStreamOpen(t *testing.T) {
	var c closeCounter
	w, _ := NewWriter(&c, Params{})
	w.Write([]byte("abc"))
	w.Close()
	r, _ := NewReader(&c, Params{}, 3)
	if got, err := io.ReadAll(r); err != nil || string(got) != "abc" {
		t.Fatal(got, err)
	}
	r.Close()
	if c.closed != 0 {
		t.Error("closed the caller's stream")
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Error(err)
	}
}

func TestLimits(t *testing.T) {
	in := sample(10_000, 4)
	p := Params{Memory: 1 << 20}
	packed, _ := Compress(nil, in, p, WithEndMarker(true))
	for _, c := range []struct {
		name   string
		limits Limits
		size   int64
		limit  string
	}{
		{"memory", Limits{MaxMemory: 1<<20 - 1}, -1, "MaxMemory"},
		{"memory exact", Limits{MaxMemory: 1 << 20}, -1, ""},
		{"output exact, to the marker", Limits{MaxTotalSize: 10_000}, -1, ""},
		{"output exact, sized", Limits{MaxTotalSize: 10_000}, 10_000, ""},
		{"output under, to the marker", Limits{MaxTotalSize: 9999}, -1, "MaxTotalSize"},
		{"output under, sized", Limits{MaxTotalSize: 9999}, 10_000, "MaxTotalSize"},
		{"declared size over the default", Limits{}, 1<<30 + 1, "MaxTotalSize"},
	} {
		_, err := Decompress(nil, packed, p, c.size, WithLimits(c.limits))
		var le *LimitError
		switch {
		case c.limit == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.limit != "" && (!errors.As(err, &le) || le.Limit != c.limit):
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if _, err := Decompress(nil, packed, Params{Memory: DefaultMaxMemory + 1}, 1); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	// The ratio is judged only when it is asked for.
	zeros := make([]byte, 33<<20)
	packed, _ = Compress(nil, zeros, p)
	if _, err := Decompress(nil, packed, p, int64(len(zeros)), WithLimits(Limits{MaxExpansionRatio: 10})); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
}

func TestParams(t *testing.T) {
	for _, p := range []Params{{Variant: 2}, {Order: 1}, {Order: 65}, {Variant: VariantI, Order: 17},
		{Memory: MinMemoryH - 1}, {Variant: VariantI, Memory: MinMemoryI - 1}, {Memory: MaxMemory + 1}, {Restore: CutOff}, {Variant: VariantI, Restore: 2}} {
		if _, err := Compress(nil, nil, p); err == nil {
			t.Errorf("%+v accepted by Compress", p)
		}
		if _, err := NewReader(nil, p, 0); err == nil {
			t.Errorf("%+v accepted by NewReader", p)
		}
	}
	for _, c := range []struct {
		header []byte
		is     error
	}{
		{[]byte{0x10}, io.ErrUnexpectedEOF},
		{[]byte{0, 0}, ErrFormat},            // order 1
		{[]byte{0x05, 0x20}, ErrUnsupported}, // freeze
		{[]byte{0x05, 0x30}, ErrFormat},      // no such method
	} {
		if _, err := ParseZipHeader(c.header); !errors.Is(err, c.is) {
			t.Errorf("%x: %v", c.header, err)
		}
	}
	for _, b := range [][]byte{{6, 0, 0, 1}, {1, 0, 0, 1, 0}, {65, 0, 0, 1, 0}, {6, 0xff, 7, 0, 0}, {6, 1, 0xff, 0xff, 0x7f}} {
		if _, err := ParseProperties(b); !errors.Is(err, ErrFormat) {
			t.Errorf("%x: %v", b, err)
		}
	}
	for _, p := range []Params{LevelParams(VariantH, 1), LevelParams(VariantH, 9)} {
		b, err := p.AppendProperties(nil)
		if q, _ := ParseProperties(b); err != nil || q != p {
			t.Error(p, q, err)
		}
	}
	for _, p := range []Params{LevelParams(VariantI, 1), LevelParams(VariantI, 9)} {
		b, err := p.AppendZipHeader(nil)
		if q, _ := ParseZipHeader(b); err != nil || q != p {
			t.Error(p, q, err)
		}
	}
	if p := (Params{}).ForSize(100); p.Memory != 64<<10 {
		t.Error(p.Memory)
	}
	if p := (Params{}).ForSize(1 << 30); p.Memory != DefaultMemory {
		t.Error(p.Memory)
	}
}

func FuzzDecompress(f *testing.F) {
	in := sample(3000, 5)
	for _, c := range []struct {
		i              bool
		order, restore uint8
		memory         uint32
	}{{false, 6, 0, 1 << 16}, {false, 2, 0, MinMemoryH}, {true, 16, 0, MinMemoryI}, {true, 4, 1, MinMemoryI}} {
		p := Params{Order: int(c.order), Memory: c.memory, Restore: RestoreMethod(c.restore)}
		if c.i {
			p.Variant = VariantI
		}
		packed, err := Compress(nil, in, p, WithEndMarker(true))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(packed, c.i, c.order, c.restore, c.memory, int16(-1))
		f.Add(packed[:len(packed)/2], c.i, c.order, c.restore, c.memory, int16(len(in)))
	}
	f.Add(bytes.Repeat([]byte{0, 0xff, 0x80}, 300), false, uint8(64), uint8(0), uint32(MinMemoryH), int16(-1))
	f.Add(bytes.Repeat([]byte{0xfe, 0x01, 0x7f}, 300), true, uint8(16), uint8(1), uint32(MinMemoryI), int16(-1))
	f.Fuzz(func(t *testing.T, data []byte, variantI bool, order, restore uint8, memory uint32, size int16) {
		p := Params{Order: int(order), Memory: memory % (1 << 20), Restore: RestoreMethod(restore)}
		if variantI {
			p.Variant = VariantI
		}
		limits := WithLimits(Limits{MaxTotalSize: 1 << 16})
		// The same answer whatever the model memory held before.
		if q, err := p.resolve(); err == nil && q.Memory <= 1<<20 {
			most := 1 << 14
			if size >= 0 {
				most = int(size)
			}
			sameOverJunk(t, q, data, most, junks(byte(len(data))))
		}
		out, err := Decompress(nil, data, p, int64(size), limits)
		if err != nil {
			return
		}
		// What was decoded compresses and decodes back.
		packed, err := Compress(nil, out, p, WithEndMarker(true))
		if err != nil {
			t.Fatal(err)
		}
		back, err := Decompress(nil, packed, p, -1, limits)
		if err != nil || !bytes.Equal(back, out) {
			t.Fatalf("round trip of %d bytes: %d, %v", len(out), len(back), err)
		}
	})
}
