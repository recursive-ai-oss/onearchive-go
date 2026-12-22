package flatecore

import (
	"slices"
	"testing"
)

func sample() []byte {
	var b []byte
	for i := range 3000 {
		b = append(b, "the block writer and the match finder, "[i%17:]...)
	}
	return b
}

// The finders give the same matches when their entries are near overflowing.
func TestRebase(t *testing.T) {
	data := sample()
	search := func(start int) (found []Match, base int32) {
		var c HashChain
		var b BinaryTree
		c.Slide(start)
		b.Slide(start)
		slid := false
		for i := 0; i < len(data); i++ {
			if !slid && i == len(data)/2 {
				slid = true
				c.Slide(2000)
				b.Slide(2000)
				data = data[2000:]
				i -= 2000
			}
			l, d, _ := c.FindLongest(data, i, 16)
			found = append(found, Match{uint16(l), uint16(d)})
			found, _ = b.Find(data, i, 16, found)
		}
		return found, max(c.base, b.base)
	}
	whole := data
	want, _ := search(0)
	data = whole
	got, base := search(1<<30 - 100)
	if !slices.Equal(got, want) || base > 1<<29 {
		t.Errorf("matches changed, or no rebase (base %d)", base)
	}
}
