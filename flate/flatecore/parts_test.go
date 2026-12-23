package flatecore_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/flate/flatecore"
)

func TestMisuse(t *testing.T) {
	var table flatecore.Table
	for _, lengths := range [][]uint8{{1, 1, 1}, {2, 2, 2}, {1, 16}, make([]uint8, 33)} {
		if err := table.Build(flatecore.DistanceAlphabet, lengths); !errors.Is(err, flatecore.ErrFormat) {
			t.Errorf("Build(%v) = %v", lengths, err)
		}
		if s := table.Lookup(0); s != (flatecore.Symbol{}) {
			t.Errorf("a refused table decodes %v", s)
		}
	}
	var builder flatecore.LengthBuilder
	if builder.Build(make([]uint8, 5), []uint32{1, 1, 1, 1, 1}, 2) == nil ||
		builder.Build(make([]uint8, 2), []uint32{1, 1}, 0) == nil ||
		builder.Build(make([]uint8, 1), []uint32{1}, 4) == nil {
		t.Error("the builder took arguments it cannot use")
	}
	var b flatecore.Block
	if b.AddMatch(2, 1) == nil || b.AddMatch(259, 1) == nil || b.AddMatch(3, 0) == nil || b.AddMatch(3, 32769) == nil || b.Len() != 0 {
		t.Error("the block took a match the format does not have")
	}
	b.AddLiteral('a')
	var w flatecore.BlockWriter
	if w.WriteBlock(flatecore.Stored, &b, nil, true) == nil || w.WriteBlock(flatecore.Auto, &b, []byte("ab"), true) == nil ||
		w.WriteBlock(flatecore.FixedOrStored+1, &b, nil, true) == nil || w.WriteBits(0, 33) == nil || w.BitLen() != 0 {
		t.Error("the writer took arguments it cannot use")
	}
}

func text() []byte {
	var b []byte
	for i := range 3000 {
		b = append(b, "the block writer and the match finder, "[i%17:]...)
	}
	return b
}

// parse fills blocks from data with a finder, choosing by the bytes of plan
// between literals and matches, and writes them.
func parse(t testing.TB, w *flatecore.BlockWriter, data, plan []byte) {
	var finder flatecore.HashChain
	finder.ShortMatches = true
	var block flatecore.Block
	split := flatecore.Splitter{MinEntries: 16, Threshold: 200}
	start, turn := 0, 0
	flush := func(end int, final bool) {
		var kind flatecore.BlockKind
		if len(plan) > 0 {
			kind = flatecore.BlockKind(plan[turn%len(plan)] % 5)
		}
		if err := w.WriteBlock(kind, &block, data[start:end], final); err != nil {
			t.Fatal(err)
		}
		block.Reset()
		split.Reset()
		start = end
	}
	for i := 0; i < len(data); turn++ {
		length, distance, err := finder.FindLongest(data, i, 8)
		if err != nil {
			t.Fatal(err)
		}
		if length > 0 && (len(plan) == 0 || plan[turn%len(plan)]&8 == 0) {
			if err := block.AddMatch(length, distance); err != nil {
				t.Fatal(err)
			}
			for j := i + 1; j < i+length; j++ {
				finder.Insert(data, j)
			}
			i += length
		} else {
			block.AddLiteral(data[i])
			i++
		}
		if block.Len()%32 == 0 {
			if cut, err := split.ShouldSplit(&block); err != nil {
				t.Fatal(err)
			} else if cut {
				flush(i, false)
			}
		}
	}
	flush(len(data), true)
	w.Align()
}

func FuzzBlockWriter(f *testing.F) {
	f.Add([]byte(""), []byte(nil))
	f.Add([]byte("abababababababab"), []byte{1, 8, 2})
	f.Add(text()[:4000], []byte{0, 3, 4, 2})
	f.Add(make([]byte, 70000), []byte{1})
	f.Fuzz(func(t *testing.T, data, plan []byte) {
		var w flatecore.BlockWriter
		parse(t, &w, data, plan)
		got, err := flate.Decompress(nil, w.Bytes())
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("decodes %d bytes of %d: %v", len(got), len(data), err)
		}
	})
}

// Any lengths, data and pieces: tables and readers never fail but by an error.
func FuzzDecode(f *testing.F) {
	fixed, _ := flatecore.FixedLengths()
	f.Add(uint8(0), fixed[:], []byte{1, 2, 3, 250, 255}, uint8(2))
	f.Add(uint8(1), []byte{0, 0, 1}, []byte{0xff}, uint8(0))
	f.Add(uint8(2), []byte{3, 3, 3, 3, 3, 2, 4, 4}, []byte{0x5a, 0xc3}, uint8(1))
	f.Add(uint8(0), []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 15}, []byte{0xff, 0x3f, 0xff}, uint8(3))
	f.Fuzz(func(t *testing.T, alphabet uint8, lengths, data []byte, piece uint8) {
		var table flatecore.Table
		_ = table.Build(flatecore.Alphabet(alphabet%4), lengths)
		var r flatecore.BitReader
		n := int(piece)%8 + 1
		for range 4*len(data) + 8 {
			_, err := r.Decode(&table)
			if err == nil {
				_, err = r.Bits(int(piece % 17))
			}
			if errors.Is(err, io.ErrUnexpectedEOF) && len(data) > 0 {
				k := min(n, len(data))
				r.Feed(data[:k])
				data = data[k:]
				continue
			}
			if err != nil {
				break
			}
		}
		r.Peek(32)
		r.Align()
		_, _ = r.Read(make([]byte, 5))
	})
}

// Any positions, settings and slides: every match reported by the chain is
// real, and neither finder reads out of bounds.
func FuzzMatchFinder(f *testing.F) {
	f.Add(text()[:600], []byte{1, 0, 9, 200, 3}, uint16(0), uint16(0))
	f.Add(make([]byte, 700), []byte{0, 1, 255}, uint16(100), uint16(5))
	f.Fuzz(func(t *testing.T, data, steps []byte, window, nice uint16) {
		if len(steps) == 0 {
			return
		}
		nice %= flatecore.MaxMatch + 1
		chain := flatecore.HashChain{Window: int(window), NiceLength: int(nice), ShortMatches: window&1 == 0}
		tree := flatecore.BinaryTree{Window: int(window), NiceLength: int(nice), ShortMatches: nice&1 == 0, Final: nice&2 == 0}
		var found []flatecore.Match
		for i, k := 0, 0; i < len(data) && k < 4*len(data); k++ {
			depth := int(steps[k%len(steps)])
			if depth == 0 {
				depth = -1
			}
			l, d, err := chain.FindLongest(data, i, depth)
			if err != nil {
				t.Fatal(err)
			}
			if l > 0 && (d < 1 || d > i || l > len(data)-i || !bytes.Equal(data[i:i+l], data[i-d:i-d+l])) {
				t.Fatalf("no match of %d at %d, distance %d", l, i, d)
			}
			if found, err = tree.Find(data, i, -1, found[:0]); err != nil {
				t.Fatal(err)
			}
			for _, m := range found {
				if int(m.Distance) > i || int(m.Length) > len(data)-i {
					t.Fatalf("match %v at %d", m, i)
				}
			}
			switch s := int(steps[k%len(steps)]); {
			case s > 250:
				i = max(0, i-s) // back, without sliding
			case s > 240 && i > 0:
				n := i / 2
				chain.Slide(n)
				tree.Slide(n)
				data, i = data[n:], i-n
			case s > 230:
				chain.Reset()
				tree.Reset()
			default:
				i += s%7 + 1
			}
		}
	})
}

// Where the limit binds, the best code is at least as short as the fast one.
func TestLengthLimit(t *testing.T) {
	freq := []uint32{1, 1}
	for len(freq) < 19 {
		freq = append(freq, freq[len(freq)-1]+freq[len(freq)-2])
	}
	cost := func(fast bool) (bits, space int) {
		lengths := make([]uint8, len(freq))
		builder := flatecore.LengthBuilder{Fast: fast}
		if err := builder.Build(lengths, freq, 7); err != nil {
			t.Fatal(err)
		}
		for i, l := range lengths {
			if l < 1 || l > 7 {
				t.Fatalf("length %d", l)
			}
			bits += int(freq[i]) * int(l)
			space += 1 << (7 - l)
		}
		return bits, space
	}
	best, bestSpace := cost(false)
	fast, fastSpace := cost(true)
	if best != 29027 || best > fast || bestSpace != 128 || fastSpace != 128 {
		t.Errorf("best %d (space %d), fast %d (space %d)", best, bestSpace, fast, fastSpace)
	}
}

// A final tree finds repeats right up to the end of the data.
func TestTreeFinal(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 3)
	for _, final := range []bool{false, true} {
		tree := flatecore.BinaryTree{Final: final}
		var found []flatecore.Match
		for i := range 21 {
			found, _ = tree.Find(data, i, -1, found[:0])
		}
		if got := len(found) > 0; got != final {
			t.Errorf("final %v: %v", final, found)
		}
	}
}
