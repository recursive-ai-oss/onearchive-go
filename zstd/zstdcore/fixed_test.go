package zstdcore

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The loops with the tables of one level must find what the general ones do,
// and the tags of the rows must be compared exactly.
func TestFixedLoops(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	win := make([]byte, 0, 3<<17)
	for len(win) < 3<<17-600 {
		if n := len(win); n > 0 && r.IntN(3) == 0 {
			from := r.IntN(n)
			win = append(win, win[from:min(from+4+r.IntN(60), n)]...)
		} else {
			for range 1 + r.IntN(20) {
				win = append(win, byte('a'+r.IntN(1+r.IntN(20))))
			}
		}
	}
	for _, level := range []int{1, 3} {
		p, err := LevelParameters(level, -1, 0)
		if err != nil {
			t.Fatal(err)
		}
		var a, b MatchFinder
		if a.Reset(p) != nil || b.Reset(p) != nil {
			t.Fatal("Reset")
		}
		var x, y Block
		for at := 0; at < len(win); at += MaxBlockSize {
			end := min(at+MaxBlockSize, len(win))
			x.Reset()
			y.Reset()
			var fixed, general int
			if level == 1 {
				fixed = a.fast1(win[:end], at, InitialRepeats(), &x)
				general = b.fast(win[:end], at, InitialRepeats(), &y)
			} else {
				fixed = a.doubleFast3(win[:end], at, InitialRepeats(), &x)
				general = b.doubleFast(win[:end], at, InitialRepeats(), &y)
			}
			if fixed != general || !slices.Equal(x.seqs, y.seqs) || !slices.Equal(x.lits, y.lits) {
				t.Fatalf("level %d, block at %d: the two loops differ", level, at)
			}
		}
	}
}

func TestSameBytes(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var p [8]byte
	for range 20000 {
		for i := range p {
			p[i] = byte(r.IntN(4)) + 0x7E*byte(r.IntN(3))
		}
		tag := p[r.IntN(8)] + byte(r.IntN(2))
		var want uint32
		for i, c := range p {
			if c == tag {
				want |= 1 << i
			}
		}
		if got := sameBytes(p[:], uint64(tag)*0x0101010101010101); got != want {
			t.Fatalf("sameBytes(%x, %02x) = %08b, want %08b", p, tag, got, want)
		}
	}
}
