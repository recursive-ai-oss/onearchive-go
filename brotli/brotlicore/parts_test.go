package brotlicore_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/brotli/brotlicore"
)

func TestBitWriterMarks(t *testing.T) {
	var w brotlicore.BitWriter
	w.Reset([]byte("head"))
	_ = w.WriteBits(0x1ffff, 17)
	m := w.Mark()
	_ = w.WriteBits(0, 30)
	// The mark held back the first two bytes, so they may go.
	if got := w.Bytes(); string(got[:4]) != "head" {
		t.Fatalf("%q", got)
	}
	w.Discard(6)
	if err := w.Rewind(m); err != nil || w.BitLen() != 17 {
		t.Fatal(err, w.BitLen())
	}
	_ = w.WriteBits(0, 7)
	w.Align()
	if !bytes.Equal(w.Bytes(), []byte{1}) {
		t.Fatalf("%x", w.Bytes())
	}
	ahead := w.Mark()
	w.Discard(1)
	if err := w.Rewind(m); err == nil {
		t.Fatal("rewound past discarded bytes")
	}
	w.Reset(nil)
	if err := w.Rewind(ahead); err == nil {
		t.Fatal("rewound forwards")
	}
}

func TestBitReader(t *testing.T) {
	r := brotlicore.NewBitReader([]byte{0x0d, 'a', 'b'})
	if v, err := r.Bits(3); v != 5 || err != nil {
		t.Fatal(v, err)
	}
	if _, err := r.Read(make([]byte, 1)); err == nil {
		t.Fatal("read between bytes")
	}
	if r.Align() {
		t.Fatal("the padding held a one")
	}
	if _, err := r.Bits(32); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	r.Feed([]byte("cd"))
	p := make([]byte, 9)
	n, err := r.Read(p)
	if string(p[:n]) != "abcd" || err != nil || r.Offset() != 5 {
		t.Fatal(n, err, r.Offset())
	}
}

func TestRefusals(t *testing.T) {
	var tab brotlicore.Table
	for _, l := range [][]uint8{nil, {1}, {1, 1, 1}, {2, 2, 2}, {1, 16}, make([]uint8, 705)} {
		if err := tab.Build(l); !errors.Is(err, brotlicore.ErrFormat) {
			t.Error(l, err)
		}
		if s, _ := tab.Lookup(0); s != -1 {
			t.Error("a table after a refusal")
		}
	}
	var w brotlicore.BitWriter
	for _, l := range [][]uint8{nil, {0, 0}, {1, 1, 1}, {2, 2, 2}, {16, 0}, make([]uint8, 705)} {
		if err := w.WriteCode(l); err == nil || w.BitLen() != 0 {
			t.Error(l, err)
		}
	}
	if n := len(brotlicore.Dictionary()); n != 122784 {
		t.Error(n)
	}
	longest := 0
	for id := range brotlicore.NumTransforms {
		for _, short := range []string{"", "a", "\xc3", "\xe2\x82"} {
			if _, err := brotlicore.AppendTransform(nil, short, id); err != nil {
				t.Error(id, err)
			}
		}
		out, _ := brotlicore.AppendTransform(nil, "abcdefghijklmnopqrstuvwx", id)
		longest = max(longest, len(out))
	}
	if longest != brotlicore.MaxTransformedLength {
		t.Error(longest)
	}
}

// The cost of the cheapest code within a limit, checked by trying every code.
func TestLengthsAreCheapest(t *testing.T) {
	var b brotlicore.LengthBuilder
	for _, freq := range [][]uint32{{1, 1, 2, 3, 5, 8, 13}, {1, 1, 1, 1, 100}, {7, 0, 1, 90, 2, 2, 40, 1}} {
		for limit := 3; limit <= 6; limit++ {
			lengths := make([]uint8, len(freq))
			if err := b.Build(lengths, freq, limit); err != nil {
				t.Fatal(err)
			}
			cost, space := 0, 0
			for i, l := range lengths {
				if l != 0 {
					cost, space = cost+int(l)*int(freq[i]), space+1<<(limit-int(l))
				}
			}
			if best := cheapest(freq, limit, 0, 1<<limit); cost != best || space != 1<<limit {
				t.Error(freq, limit, lengths, cost, best)
			}
		}
	}
}

// cheapest is the least cost of coding the symbols from i on in the space left.
func cheapest(freq []uint32, limit, i, space int) int {
	if i == len(freq) {
		return 0
	}
	if freq[i] == 0 {
		return cheapest(freq, limit, i+1, space)
	}
	best := 1 << 30
	for l := 1; l <= limit; l++ {
		if need := 1 << (limit - l); need <= space {
			best = min(best, l*int(freq[i])+cheapest(freq, limit, i+1, space-need))
		}
	}
	return best
}

// FuzzTable builds tables from arbitrary lengths and decodes arbitrary bits.
func FuzzTable(f *testing.F) {
	f.Add([]byte{2, 1, 3, 3}, []byte{0xd9, 0xff})
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 15}, []byte{0xff, 0xff, 0xff})
	f.Add([]byte{1, 1}, []byte{})
	f.Fuzz(func(t *testing.T, lengths, data []byte) {
		var tab brotlicore.Table
		if tab.Build(lengths) != nil {
			return
		}
		r := brotlicore.NewBitReader(data)
		for used := 0; ; {
			s, err := r.Decode(&tab)
			if err != nil {
				return
			}
			if used += int(lengths[s]); lengths[s] == 0 || used > 8*len(data) {
				t.Fatalf("symbol %d of length %d, %d bits of %d", s, lengths[s], used, 8*len(data))
			}
		}
	})
}

// FuzzParts writes the code of arbitrary bytes and has package brotli read it.
func FuzzParts(f *testing.F) {
	f.Add([]byte("a"))
	f.Add([]byte("ab"))
	f.Add([]byte("abracadabra"))
	f.Add([]byte{0, 0, 0, 1, 2, 3, 4, 250, 250, 250, 250, 250, 250, 250, 250})
	f.Fuzz(func(t *testing.T, seed []byte) {
		if len(seed) == 0 {
			return
		}
		data := bytes.Repeat(seed, 1090/len(seed)+1)
		data = data[:min(len(data), 2113)]
		packed, err := huffmanOnly(data)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := brotli.Decompress(nil, packed)
		if err != nil || !bytes.Equal(plain, data) {
			t.Fatal(err)
		}
	})
}
