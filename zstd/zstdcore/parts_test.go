package zstdcore

import (
	"bytes"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
)

// sample is text-like data with repeats at many distances.
func sample(n int) []byte {
	r := rand.New(rand.NewPCG(1, 2))
	words := []string{"frame", "block", "window", "match", "literal", "offset", "table", "state", " ", ", "}
	var b []byte
	for len(b) < n {
		if len(b) > 5000 && r.IntN(20) == 0 {
			from := len(b) - 1 - r.IntN(5000)
			b = append(b, b[from:min(len(b), from+r.IntN(80))]...)
		}
		b = append(b, words[r.IntN(len(words))]...)
		if r.IntN(8) == 0 {
			b = append(b, byte(r.IntN(256)))
		}
	}
	return b[:n]
}

// Moving the window by any amount must find what not moving it finds.
func TestSlide(t *testing.T) {
	src := sample(120000)
	const window, block = 1 << 12, 1000
	for s := Fast; s <= Ultra2; s++ {
		p := Parameters{WindowLog: 12, ChainLog: 13, HashLog: 12, SearchLog: 4, MinMatch: 4, TargetLength: 32, Strategy: s}
		if s < BinaryTreeLazy2 {
			p.ChainLog = 12
		}
		var whole, moved MatchFinder
		if err := whole.Reset(p); err != nil {
			t.Fatal(err)
		}
		if err := moved.Reset(p); err != nil {
			t.Fatal(err)
		}
		var a, b Block
		origin := 0
		for start := 0; start < len(src); start += block {
			end := min(start+block, len(src))
			// Keep more than the window, so that no match ends at the front.
			if drop := start - origin - 2*window; drop > 0 {
				moved.Slide(drop)
				origin += drop
			}
			if err := whole.Find(&a, src[:end], start, InitialRepeats(), nil); err != nil {
				t.Fatal(err)
			}
			if err := moved.Find(&b, src[origin:end], start-origin, InitialRepeats(), nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(a.Sequences(), b.Sequences()) || !bytes.Equal(a.Literals(), b.Literals()) {
				t.Fatalf("%v: the block at %d differs after sliding", s, start)
			}
		}
	}
}

func TestMisuse(t *testing.T) {
	var finder MatchFinder
	var b Block
	if finder.Find(&b, nil, 0, Repeats{}, nil) == nil || finder.Insert(nil, 0, 0) == nil {
		t.Error("a finder without Reset was used")
	}
	if finder.Reset(Parameters{}) == nil {
		t.Error("zero parameters accepted")
	}
	p, err := LevelParameters(19, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := finder.Reset(p); err != nil {
		t.Fatal(err)
	}
	src := sample(3000)
	if finder.Find(&b, src, len(src)+1, Repeats{}, nil) == nil {
		t.Error("a start past the window accepted")
	}
	// Long matches that do not fit are left out, and positions may rewind.
	bad := []LongMatch{{Position: 100, Length: 50, Distance: 1}, {Position: 10, Length: 50, Distance: 1},
		{Position: 2000, Length: 1 << 30, Distance: 1}, {Position: 200, Length: 20}}
	for range 2 {
		if err := finder.Find(&b, src, 0, Repeats{}, bad); err != nil || b.Size() != len(src) {
			t.Fatal(err, b.Size())
		}
	}
	var long LongMatcher
	if long.Find(nil, src, 0) != nil || long.Reset(LongParameters{MinMatch: 1}, 20, -1) == nil {
		t.Error("a long matcher without Reset or with a bad parameter")
	}
	if b.AddMatch(2, 1) == nil || b.AddMatch(3, 0) == nil || b.AddMatch(MaxBlockSize+1, 1) == nil {
		t.Error("a match out of range accepted")
	}
	var w BlockWriter
	if _, err := w.AppendBlock(nil, &b, src[:5], true); err == nil {
		t.Error("a block of another size accepted")
	}
	var d BlockDecoder
	if _, err := d.Decode(nil, make([]byte, 64), 0, 0, 32); err == nil {
		t.Error("a decoder without Reset was used")
	}
	var h HuffmanTable
	var e HuffmanEncodingTable
	if h.Decode(make([]byte, 4), []byte{1}) == nil || h.Decode4(make([]byte, 8), make([]byte, 16)) == nil {
		t.Error("an empty table decoded")
	}
	if _, err := e.AppendStream(nil, src); err == nil {
		t.Error("an empty table encoded")
	}
}

func TestRepeats(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	enc, dec := InitialRepeats(), InitialRepeats()
	for i := range 10000 {
		distance, literals := uint32(1+r.IntN(9)), uint32(r.IntN(3))
		got, ok := dec.Resolve(enc.Code(distance, literals), literals)
		if !ok || got != distance || enc != dec {
			t.Fatal(i, distance, literals, got, enc, dec)
		}
	}
}

// The short codes are the best of their length, the longest the encoder's own.
func TestHuffmanLimits(t *testing.T) {
	var histogram [256]uint32
	copy(histogram[:], []uint32{1, 1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987})
	var h HuffmanEncodingTable
	last := 1 << 30
	for limit := 4; limit <= 11; limit++ {
		if err := h.Build(histogram[:], limit); err != nil {
			t.Fatal(err)
		}
		lengths := h.Lengths()
		kraft := 0
		for _, n := range lengths {
			if int(n) > limit {
				t.Fatal(limit, lengths[:16])
			}
			if n > 0 {
				kraft += 1 << (limit - int(n))
			}
		}
		bits, _ := h.BitCount(histogram[:])
		// The encoder's code of 11 bits repairs Huffman's and may be a
		// little longer than the best of 10.
		most := last
		if limit == 11 {
			most += last / 50
		}
		if kraft != 1<<limit || bits > most {
			t.Fatal(limit, kraft, bits, last)
		}
		last = bits
	}
	if h.Build(histogram[:], 3) == nil {
		t.Error("16 symbols given codes of 3 bits")
	}
}

// The pricing of the public functions is the logarithm; the encoder's estimate
// stays as it was.
func TestCost(t *testing.T) {
	bits, ok := Cost([]int16{31, -1}, 5, []uint32{1000, 0})
	// 1000 log2(32/31) is 45.8 bits.
	if !ok || bits < 40*256 || bits > 50*256 {
		t.Error(float64(bits)/256, ok)
	}
}

// dictionaryEntropy is the entropy section of the test dictionary.
func dictionaryEntropy(t testing.TB) []byte {
	b, err := os.ReadFile("../testdata/records.dict")
	if err != nil {
		t.Fatal(err)
	}
	return b[8:]
}

func FuzzTables(f *testing.F) {
	entropy := dictionaryEntropy(f)
	f.Add(entropy, []byte("\x01\x5a\xa5\x80"), 3)
	f.Add([]byte{0x30, 0x6f, 0x9b, 0x03}, []byte{0xff, 0xff, 0xff, 0x01}, 200)
	f.Add([]byte{128 + 1, 0x11}, make([]byte, 16), 7)
	f.Fuzz(func(t *testing.T, description, stream []byte, count int) {
		count = int(uint(count) % 4096)
		var table Table
		if _, err := table.ReadDescription(description, 255, 9); err == nil {
			var d SequenceDecoder
			if d.Reset(&table, &table, &table, stream, count) == nil {
				for {
					if _, err := d.Next(); err != nil {
						break
					}
				}
			}
		}
		var h HuffmanTable
		if _, err := h.ReadDescription(description); err == nil {
			out := make([]byte, count)
			_ = h.Decode(out, stream)
			_ = h.Decode4(out, stream)
		}
		if _, n, err := ParseEntropy(description); err == nil && n > len(description) {
			t.Fatal(n)
		}
		r := NewBitReader(description)
		var back ReverseBitReader
		_ = back.Reset(stream)
		for i := range min(count, 64) {
			_, _ = r.Bits(i % 33)
			_, _ = back.Bits(i % 33)
		}
	})
}

func FuzzBlockDecoder(f *testing.F) {
	var finder MatchFinder
	var b Block
	var w BlockWriter
	p, _ := LevelParameters(9, -1, 0)
	_ = finder.Reset(p)
	src := sample(4000)
	_ = finder.Find(&b, src, 0, InitialRepeats(), nil)
	block, err := w.AppendBlock(nil, &b, src, true)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(block[3:], []byte("history"), true)
	f.Add([]byte{0, 0}, []byte{}, false)
	entropy, n, err := ParseEntropy(dictionaryEntropy(f))
	if err != nil {
		f.Fatal(err)
	}
	dictionary := dictionaryEntropy(f)[n:]
	f.Fuzz(func(t *testing.T, content, history []byte, withDictionary bool) {
		var d BlockDecoder
		if withDictionary {
			d.Reset(1<<16, entropy, dictionary)
		} else {
			d.Reset(1<<16, nil, nil)
		}
		out := make([]byte, len(history)+d.BlockSize()+Slack)
		op := copy(out, history)
		for range 2 { // the second may take over from the first
			n, err := d.Decode(content, out, 0, op, len(out)-Slack)
			if err != nil {
				return
			}
			if n < op || n > len(out)-Slack {
				t.Fatal(n)
			}
		}
	})
}

// Whatever the input, block size and strategy, the parts write a block that
// reads back.
func FuzzRoundTrip(f *testing.F) {
	f.Add(sample(9000), uint8(0), uint16(700))
	f.Add(sample(9000), uint8(7), uint16(65535))
	f.Add(bytes.Repeat([]byte{7}, 100), uint8(4), uint16(3))
	f.Fuzz(func(t *testing.T, src []byte, strategy uint8, size uint16) {
		p := Parameters{WindowLog: 10, ChainLog: 10, HashLog: 11, SearchLog: 3, MinMatch: 3 + int(size%5), TargetLength: 24, Strategy: Strategy(strategy % 9)}
		var finder MatchFinder
		if err := finder.Reset(p); err != nil {
			t.Fatal(err)
		}
		var long LongMatcher
		if err := long.Reset(LongParameters{MinMatch: 16, RateLog: 1}, 10, -1); err != nil {
			t.Fatal(err)
		}
		var b Block
		var w BlockWriter
		var d BlockDecoder
		d.Reset(1<<10, nil, nil)
		out := make([]byte, len(src)+Slack)
		step := 1 + int(size)%1024
		for start := 0; start < len(src); start += step {
			end := min(start+step, len(src))
			if err := finder.Find(&b, src[:end], start, w.Repeats(), long.Find(nil, src[:end], start)); err != nil {
				t.Fatal(err)
			}
			block, err := w.AppendBlock(nil, &b, src[start:end], end == len(src))
			if err != nil {
				t.Fatal(err)
			}
			switch BlockKind(block[0] >> 1 & 3) {
			case RawBlock:
				copy(out[start:], block[3:])
			case RLEBlock:
				copy(out[start:end], bytes.Repeat(block[3:4], end-start))
			default:
				if n, err := d.Decode(block[3:], out, 0, start, end); err != nil || n != end {
					t.Fatal(n, end, err)
				}
			}
		}
		if !bytes.Equal(out[:len(src)], src) {
			t.Fatal("the blocks read back differently")
		}
	})
}

// The four streams are decoded side by side while each has a whole word left, so
// every length of stream and every depth of tree has a tail of its own.
func TestHuffmanStreamLengths(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, symbols := range []int{2, 3, 17, 128} {
		for _, size := range []int{6, 7, 23, 24, 44, 45, 63, 64, 100, 257, 1001, 5000} {
			src := make([]byte, size)
			for i := range src {
				// Skewed, so that codes differ in length.
				src[i] = byte(r.IntN(r.IntN(symbols) + 1))
			}
			src[0], src[1] = 0, 1
			var histogram [256]uint32
			for _, c := range src {
				histogram[c]++
			}
			var e HuffmanEncodingTable
			if err := e.Build(histogram[:], 11); err != nil {
				t.Fatal(err)
			}
			tree, err := e.AppendDescription(nil)
			if err != nil {
				continue // too many symbols for direct weights
			}
			var h HuffmanTable
			if _, err := h.ReadDescription(tree); err != nil {
				t.Fatal(err)
			}
			streams, err := e.AppendStreams4(nil, src)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]byte, size)
			if err := h.Decode4(got, streams); err != nil || !bytes.Equal(got, src) {
				t.Fatalf("%d symbols, %d bytes: %v", symbols, size, err)
			}
			// A byte short at the end of the last stream.
			if h.Decode4(got, streams[:len(streams)-1]) == nil && bytes.Equal(got, src) {
				t.Fatalf("%d symbols, %d bytes: a cut stream decoded", symbols, size)
			}
		}
	}
}
