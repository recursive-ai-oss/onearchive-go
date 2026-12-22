package lzmacore_test

import (
	"bytes"
	"errors"
	"math"
	"math/rand/v2"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

func words(n int) []byte {
	r := rand.New(rand.NewPCG(3, 4))
	var b []byte
	for len(b) < n {
		b = append(b, []string{"range ", "coder ", "model ", "state ", "match ", "slot "}[r.IntN(6)]...)
	}
	return b[:n]
}

// decode reads a bare stream of n bytes, its input arriving piece by piece and
// its output taken most bytes at a time.
func decode(t *testing.T, d *lzmacore.Decoder, packed []byte, n, piece, most int) []byte {
	t.Helper()
	if err := d.StartRange(packed); err != nil {
		t.Fatal(err)
	}
	d.SetSize(int64(n))
	var out []byte
	for at, have := 5, 5; ; {
		p, used, status := d.Decode(packed[at:have], have == len(packed), most)
		if len(p) > most {
			t.Fatalf("%d bytes written, %d allowed", len(p), most)
		}
		at += used
		out = append(out, p...)
		switch status {
		case lzmacore.StatusMore:
		case lzmacore.StatusNeedInput:
			have += min(piece, len(packed)-have)
		case lzmacore.StatusEnd:
			return out
		default:
			t.Fatal(status)
		}
	}
}

func TestDecoderPieces(t *testing.T) {
	data := words(200_000)
	packed, props, err := lzma.CompressRaw(nil, data, 4, lzma.WithDictionarySize(1<<16))
	if err != nil {
		t.Fatal(err)
	}
	var d lzmacore.Decoder
	for _, c := range []struct{ piece, most int }{{1, math.MaxInt}, {7, 3}, {math.MaxInt32, 1}, {4096, 65536}} {
		d.Reset(props.DictionarySize)
		if err := d.SetProperties(props.LC, props.LP, props.PB); err != nil {
			t.Fatal(err)
		}
		if got := decode(t, &d, packed, len(data), c.piece, c.most); !bytes.Equal(got, data) {
			t.Errorf("pieces %d, %d: other data", c.piece, c.most)
		}
	}
	// A hint that was too small costs nothing but memory.
	for _, hint := range []int64{0, 10, 5000, 70_000} {
		var d lzmacore.Decoder
		d.Reset(props.DictionarySize)
		d.Expect(hint)
		if err := d.SetProperties(props.LC, props.LP, props.PB); err != nil {
			t.Fatal(err)
		}
		if got := decode(t, &d, packed, len(data), math.MaxInt32, math.MaxInt); !bytes.Equal(got, data) {
			t.Errorf("hint %d: other data", hint)
		}
	}
}

// Out of order use is refused, not a panic.
func TestMisuse(t *testing.T) {
	var d lzmacore.Decoder
	if _, _, status := d.Decode([]byte{1, 2, 3}, true, 10); status != lzmacore.StatusNotStarted {
		t.Errorf("zero Decoder: %v", status)
	}
	if d.Store([]byte("a"), 10) != nil || d.StartRange(make([]byte, 5)) == nil {
		t.Error("zero Decoder took data")
	}
	d.ResetState()
	d.ResetDictionary()
	if d.SetProperties(9, 0, 0) == nil || d.SetProperties(0, 5, 0) == nil || d.SetProperties(0, 0, -1) == nil {
		t.Error("properties out of range taken")
	}

	for _, cfg := range []lzmacore.Config{{DictionarySize: 1}, {LC: 9}, {LP: 5}, {PB: -1}, {MatchFinder: 9},
		{NiceLength: 274}, {Depth: -1}, {LazyLength: -1}} {
		if _, err := lzmacore.NewEncoder(cfg); err == nil {
			t.Errorf("%+v taken", cfg)
		}
	}

	if _, err := lzmacore.NewRangeDecoder([]byte{1, 0, 0, 0, 0}); err == nil {
		t.Error("first byte 1 taken")
	}
	r, err := lzmacore.NewRangeDecoder(make([]byte, 5))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.DirectBits(32); err == nil {
		t.Error("read past the end")
	}
	if _, err := new(lzmacore.RangeDecoder).Tree(make([]uint16, 8)); err == nil {
		t.Error("zero RangeDecoder decoded")
	}

	var e lzmacore.Encoder
	if e.Fill([]byte("ab")) != 0 || e.Encode(true, 10, math.MinInt) != 0 || len(e.Coded(5)) != 0 {
		t.Error("zero Encoder took data")
	}
	e.ResetState()
	e.EndMarker()

	short := make([]uint16, 4)
	lzmacore.NewRangeEncoder(nil).ReverseTree(short, 0, 3)
	if _, err := r.ReverseTree(short, 3); err == nil {
		t.Error("short tree decoded")
	}

	var chain lzmacore.HashChain
	var tree lzmacore.BinaryTree
	data := []byte("abababab")
	for _, pos := range []int{-1, 8, 99} {
		a, errA := chain.Find(data, pos, -1, nil)
		b, errB := tree.Find(data, pos, -1, nil)
		if a != nil || b != nil {
			t.Errorf("matches at %d", pos)
		}
		if err := errors.Join(errA, errB, chain.Insert(data, pos), tree.Insert(data, pos, -1)); err != nil {
			t.Fatal(err)
		}
	}
	chain.Slide(100)
	chain.Reset()
	tree.Reset()
}

// real checks every match reported at pos against the data.
func realMatches(t *testing.T, data []byte, pos, window int, found []lzmacore.Match) {
	t.Helper()
	best := 1
	for _, m := range found {
		d := int(m.Distance)
		if m.Length <= best || m.Length > lzmacore.MaxMatch || d < 1 || d > window || d > pos || pos+m.Length > len(data) ||
			!bytes.Equal(data[pos:pos+m.Length], data[pos-d:][:m.Length]) {
			t.Fatalf("at %d: false match %+v after length %d", pos, m, best)
		}
		best = m.Length
	}
}

// The last positions of the data are not yet in a tree, and are matched all the
// same, both before and after it grows.
func TestTreeTail(t *testing.T) {
	data := words(3000)
	var tree lzmacore.BinaryTree
	var chain lzmacore.HashChain
	for pos := range len(data) {
		seen := data[:min(len(data), pos+1+pos%400)]
		if pos >= 1500 {
			seen = data
		}
		a, errA := tree.Find(seen, pos, -1, nil)
		b, errB := chain.Find(seen, pos, -1, nil)
		if err := errors.Join(errA, errB); err != nil {
			t.Fatal(err)
		}
		realMatches(t, seen, pos, len(data), a)
		longest := func(m []lzmacore.Match) int {
			if len(m) == 0 {
				return 0
			}
			return m[len(m)-1].Length
		}
		// A chain holds every position that has four bytes after it.
		if len(seen) == len(data) && longest(b) >= 4 && longest(a) < longest(b) {
			t.Fatalf("at %d: the tree finds %d bytes, a chain %d", pos, longest(a), longest(b))
		}
	}
}

func FuzzMatchFinder(f *testing.F) {
	f.Add(words(600), uint8(4), uint16(100), uint8(16), uint8(3))
	f.Add(bytes.Repeat([]byte{7}, 700), uint8(2), uint16(1), uint8(0), uint8(0))
	f.Add([]byte("abcabcabcabc"), uint8(3), uint16(0), uint8(2), uint8(40))
	f.Fuzz(func(t *testing.T, data []byte, hash uint8, window uint16, nice, stride uint8) {
		data = data[:min(len(data), 4096)]
		reach := int(window)
		if reach == 0 {
			reach = 8 << 20
		}
		// Settings in range: 0 or 3 or 4 bytes hashed for a chain, and 2 for a
		// tree; a nice length of at least 4, or 0.
		shortest := int(nice)
		if shortest > 0 {
			shortest = max(shortest, 4)
		}
		chain := &lzmacore.HashChain{HashBytes: []int{0, 3, 4}[hash%3], Window: int(window), NiceLength: shortest}
		tree := &lzmacore.BinaryTree{HashBytes: []int{0, 2, 3, 4}[hash%4], Window: int(window), NiceLength: shortest}
		depth := int(stride % 8)
		if depth == 0 {
			depth = -1
		}
		for pos := 0; pos < len(data); pos += 1 + int(stride%50) {
			// The data grows as it goes.
			seen := data[:min(len(data), pos+1+int(nice))]
			a, errA := chain.Find(seen, pos, depth, nil)
			b, errB := tree.Find(seen, pos, depth, nil)
			if err := errors.Join(errA, errB); err != nil {
				t.Fatal(err)
			}
			realMatches(t, seen, pos, reach, a)
			realMatches(t, seen, pos, reach, b)
		}
	})
}

// Anything fed to the decoder, in any order of resets, ends in bytes or a
// status.
func FuzzDecoder(f *testing.F) {
	packed, _, _ := lzma.CompressRaw(nil, words(3000), 6)
	f.Add(packed, uint8(3), uint8(0), uint8(2), uint16(4096), int32(3000), uint16(100))
	f.Add(packed, uint8(8), uint8(4), uint8(4), uint16(0), int32(-1), uint16(1))
	f.Add([]byte{0, 255, 255, 255, 255, 1, 2, 3}, uint8(0), uint8(0), uint8(0), uint16(1), int32(9), uint16(7))
	f.Fuzz(func(t *testing.T, src []byte, lc, lp, pb uint8, dict uint16, size int32, most uint16) {
		var d lzmacore.Decoder
		d.Reset(uint32(dict))
		d.Expect(int64(size) / 3)
		if d.SetProperties(int(lc%9), int(lp%5), int(pb%5)) != nil {
			t.Fatal("properties refused")
		}
		if size%5 == 0 {
			d.SetOutput(nil, len(src))
		}
		total := 0
		for i := 0; i < 8 && len(src) >= 5 && total < 1<<20; i++ {
			if d.StartRange(src) != nil {
				total += len(d.Store(src, int(most)))
				src = src[1:]
				continue
			}
			src = src[5:]
			d.SetSize(int64(size) >> i)
			for total < 1<<20 {
				out, used, status := d.Decode(src, i%2 == 0, int(most))
				total += len(out)
				src = src[used:]
				if status != lzmacore.StatusMore || len(out) == 0 && used == 0 {
					break
				}
			}
			switch i % 4 {
			case 1:
				d.ResetDictionary()
			case 2:
				d.ResetState()
			}
		}
	})
}

// Chunks of any size, with or without a state reset before each, make a stream
// that lzma reads back.
func FuzzEncoderChunks(f *testing.F) {
	f.Add(words(20_000), uint16(1000), uint16(65535), uint8(5))
	f.Add([]byte("a"), uint16(1), uint16(40), uint8(0))
	f.Add(words(5000), uint16(60000), uint16(64), uint8(3))
	f.Fuzz(func(t *testing.T, data []byte, maxInput, maxOutput uint16, mode uint8) {
		data = data[:min(len(data), 1<<16)]
		enc, err := lzmacore.NewEncoder(lzmacore.Config{DictionarySize: 4096, LC: 3, PB: 2,
			MatchFinder: lzmacore.MatchFinder(mode%5 + 1), NiceLength: 16, Fast: mode&8 != 0})
		if err != nil {
			t.Fatal(err)
		}
		var out []byte
		control := byte(0xE0)
		for rest := data; len(rest) > 0 || enc.Buffered() > 0; {
			rest = rest[enc.Fill(rest):]
			rc := enc.Range()
			rc.Reset(rc.Bytes()[:0])
			n := enc.Encode(len(rest) == 0, max(int(maxInput), 1), max(int(maxOutput), 64))
			if n <= 0 || n > max(int(maxInput), 1) {
				t.Fatalf("%d bytes coded", n)
			}
			rc.Flush()
			p := rc.Bytes()
			if len(p) > max(int(maxOutput), 64) {
				t.Fatalf("%d bytes written, %d allowed", len(p), maxOutput)
			}
			out = append(out, control|byte((n-1)>>16), byte((n-1)>>8), byte(n-1), byte((len(p)-1)>>8), byte(len(p)-1))
			if control >= 0xC0 {
				out = append(out, 93)
			}
			out = append(out, p...)
			control = 0x80
			if mode&16 != 0 {
				enc.ResetState()
				control = 0xA0
			}
		}
		back, err := lzma.DecompressLZMA2(nil, append(out, 0), lzma.DictionaryProperty(4096))
		if err != nil || !bytes.Equal(back, data) {
			t.Fatal("did not come back:", err)
		}
	})
}
