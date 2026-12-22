package lzip

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"runtime"
	"testing"
	"testing/iotest"
)

func sample(n int) []byte {
	r := rand.New(rand.NewSource(int64(n)))
	words := []string{"block ", "stream ", "index ", "footer ", "\xE8\x00\x01\x00\x00", "\n"}
	var b []byte
	for len(b) < n {
		b = append(b, words[r.Intn(len(words))]...)
		if r.Intn(20) == 0 {
			b = append(b, byte(r.Intn(256)))
		}
	}
	return b[:n]
}

func written(t testing.TB, data []byte, step int, opts ...WriterOption) []byte {
	var out bytes.Buffer
	z, err := NewWriter(&out, 1, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(data); i += step {
		if _, err := z.Write(data[i:min(i+step, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

var variants = map[string][]WriterOption{
	"plain":   nil,
	"members": {WithMemberSize(10000)},
	"small":   {WithMemberSize(4097), WithDictionarySize(5000), WithMatchLength(5)},
}

func TestRoundTrip(t *testing.T) {
	for name, opts := range variants {
		for _, n := range []int{0, 1, 15, 100, 100000} {
			data := sample(n)
			want, err := Compress([]byte("x"), data, 1, opts...)
			if err != nil {
				t.Fatal(name, err)
			}
			want = want[1:]
			for _, step := range []int{1 + n/1000, 4097, 1 << 30} {
				if !bytes.Equal(written(t, data, step, opts...), want) {
					t.Fatalf("%s, %d bytes: writing %d at a time differs", name, n, step)
				}
			}
			got, err := Decompress([]byte("y"), want)
			if err != nil || !bytes.Equal(got[1:], data) {
				t.Fatalf("%s, %d bytes: Decompress: %v", name, n, err)
			}
			r := NewReader(bytes.NewReader(want))
			if err := iotest.TestReader(r, data); err != nil {
				t.Fatal(name, n, err)
			}
			r.Reset(iotest.OneByteReader(bytes.NewReader(want)))
			if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%s, %d bytes: one byte at a time: %v", name, n, err)
			}
		}
	}
}

func TestSameBytesWhateverTheSplitAndProcessors(t *testing.T) {
	zeros := make([]byte, 3<<20)
	for _, opts := range [][]WriterOption{nil, {WithMemberSize(1 << 20)}} {
		want, err := Compress(nil, zeros, 1, opts...)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range []int{777, 65536, 1<<20 + 1} {
			if !bytes.Equal(written(t, zeros, step, opts...), want) {
				t.Fatalf("writing %d at a time differs", step)
			}
		}
		old := runtime.GOMAXPROCS(1)
		same := bytes.Equal(written(t, zeros, 100000, opts...), want)
		runtime.GOMAXPROCS(old)
		if !same {
			t.Fatal("one processor gives different bytes")
		}
	}
}

func TestMembersAndTrailingData(t *testing.T) {
	a, _ := Compress(nil, []byte("one "), 1)
	b, _ := Compress(nil, []byte("two"), 9)
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	if got, err := Decompress(nil, join(a, b)); err != nil || string(got) != "one two" {
		t.Fatalf("%q, %v", got, err)
	}
	for _, tail := range [][]byte{{1}, make([]byte, 40), []byte("junk"), a[:3]} {
		data := join(a, tail)
		if _, err := Decompress(nil, data); !errors.Is(err, ErrFormat) {
			t.Errorf("tail % x: %v", tail, err)
		}
		r := NewReader(bytes.NewReader(data), WithTrailingData())
		got, err := io.ReadAll(r)
		if err != nil || string(got) != "one " || r.InputOffset() != int64(len(a)) ||
			int(r.InputOffset())+len(r.Buffered()) != len(data) {
			t.Errorf("tail % x: %q, %v, %d used", tail, got, err, r.InputOffset())
		}
	}
}

func TestDictionaryBytes(t *testing.T) {
	// The example of the lzip manual.
	if n, err := DictionarySize(0xD3); err != nil || n != 320<<10 {
		t.Fatal(n, err)
	}
	for code := range 256 {
		n, err := DictionarySize(byte(code))
		if err != nil {
			continue
		}
		if got, err := DictionaryByte(n); err != nil || got != byte(code) {
			t.Fatalf("%#02x codes %d, which is coded %#02x, %v", code, n, got, err)
		}
		if n < MaxDictionarySize {
			next, _ := DictionaryByte(n + 1)
			if m, _ := DictionarySize(next); m <= n {
				t.Fatalf("%d is coded as %d", n+1, m)
			}
		}
	}
	for _, code := range []byte{0x0B, 0x1E, 0x2C, 0xEC} {
		if _, err := DictionarySize(code); err == nil {
			t.Errorf("%#02x accepted", code)
		}
	}
}

func TestDamage(t *testing.T) {
	data := sample(3000)
	good, _ := Compress(nil, data, 1, WithMemberSize(1000))
	for n := range len(good) {
		got, err := Decompress(nil, good[:n])
		// A cut at the end of a member leaves a shorter file that is whole.
		if err == nil && (len(got)%1000 != 0 || !bytes.Equal(got, data[:len(got)])) || err != nil && !errors.Is(err, ErrFormat) {
			t.Fatalf("cut to %d bytes: %v", n, err)
		}
		bad := bytes.Clone(good)
		bad[n] ^= 0x40
		got, err = Decompress(nil, bad)
		if err == nil && !bytes.Equal(got, data) {
			t.Fatalf("byte %d damaged: accepted %d bytes", n, len(got))
		}
	}
}

func TestLimits(t *testing.T) {
	data, _ := Compress(nil, make([]byte, 5000), 1)
	large, _ := Compress(nil, make([]byte, 40<<20), 0)
	for name, l := range map[string]Limits{
		"output": {MaxTotalSize: 4999}, "window": {MaxWindowSize: 1000},
		"memory": {MaxMemory: 1000}, "ratio": {MaxExpansionRatio: 1},
	} {
		src := data
		if name == "ratio" {
			src = large
		}
		if _, err := Decompress(nil, src, WithLimits(l)); !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := io.ReadAll(NewReader(bytes.NewReader(src), WithLimits(l))); !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestArguments(t *testing.T) {
	for _, opts := range [][]WriterOption{
		{WithDictionarySize(4095)}, {WithDictionarySize(MaxDictionarySize + 1)},
		{WithMatchLength(4)}, {WithMatchLength(274)}, {WithMemberSize(-1)},
	} {
		if _, err := NewWriter(io.Discard, 1, opts...); err == nil {
			t.Error("accepted")
		}
		if _, err := Compress(nil, nil, 1, opts...); err == nil {
			t.Error("accepted")
		}
	}
	if _, err := NewWriter(io.Discard, 10); err == nil {
		t.Error("level 10 accepted")
	}
}

type closeRecorder struct {
	bytes.Buffer
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestClose(t *testing.T) {
	sink := &closeRecorder{}
	w, _ := NewWriter(sink, 1)
	w.Write([]byte("data"))
	if err := w.Close(); err != nil || sink.closed {
		t.Fatal("Close closed the writer or failed", err)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	r := NewReader(sink)
	if _, err := io.ReadFull(r, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || sink.closed {
		t.Fatal("Close closed the reader or failed", err)
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
}

func FuzzReader(f *testing.F) {
	for _, opts := range variants {
		b, _ := Compress(nil, sample(300), 1, opts...)
		f.Add(b)
		f.Add(append(append(bytes.Clone(b), 0, 0, 0, 0), b...))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		l := WithLimits(Limits{MaxTotalSize: 1 << 20, MaxWindowSize: 1 << 20})
		one, err := Decompress(nil, data, l)
		streamed, serr := io.ReadAll(NewReader(bytes.NewReader(data), l))
		if (err == nil) != (serr == nil) || err == nil && !bytes.Equal(one, streamed) {
			t.Fatalf("one call: %v; reader: %v", err, serr)
		}
	})
}
