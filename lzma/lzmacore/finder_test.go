package lzmacore_test

import (
	"testing"

	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// "needle42" is at 10 and again at 40.
var haystack = []byte("..........needle42abcdefghijklmnopqrstuvneedle42 and then some more")

type finder interface {
	Find(data []byte, pos, depth int, dst []lzmacore.Match) ([]lzmacore.Match, error)
	Next() int
	Skip(int)
	Slide(int)
}

// finders runs a test with each finder, find giving the distance of the longest
// match at pos, or 0.
func finders(t *testing.T, window int, test func(t *testing.T, m finder, find func(data []byte, pos int) int)) {
	for name, m := range map[string]finder{
		"chain": &lzmacore.HashChain{Window: window, NiceLength: 8},
		"tree":  &lzmacore.BinaryTree{Window: window, NiceLength: 8},
	} {
		t.Run(name, func(t *testing.T) {
			test(t, m, func(data []byte, pos int) int {
				found, err := m.Find(data, pos, -1, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(found) == 0 {
					return 0
				}
				return int(found[len(found)-1].Distance)
			})
		})
	}
}

func TestFinderIndexesPassedPositions(t *testing.T) {
	finders(t, 0, func(t *testing.T, m finder, find func([]byte, int) int) {
		find(haystack, 0)
		if d := find(haystack, 40); d != 30 || m.Next() != 41 {
			t.Errorf("distance %d, next %d", d, m.Next())
		}
		if d := find(haystack, 10); d != 0 || m.Next() != 41 {
			t.Errorf("before Next: distance %d, next %d", d, m.Next())
		}
	})
}

func TestFinderSkip(t *testing.T) {
	finders(t, 0, func(t *testing.T, m finder, find func([]byte, int) int) {
		m.Skip(2)
		if m.Next() != 2 {
			t.Errorf("next %d before the first search", m.Next())
		}
		find(haystack, 2)
		m.Skip(20)
		m.Skip(3)
		if d := find(haystack, 40); d != 0 || m.Next() != 41 {
			t.Errorf("distance %d, next %d", d, m.Next())
		}
	})
}

// Skipping keeps the links of what is indexed after it in step, within the
// window and past it, as the window goes round many times.
func TestFinderSkipKeepsLinks(t *testing.T) {
	data := make([]byte, 40000)
	for i := range data {
		data[i] = "abcdefg"[(i*i/7+i/300)%7]
	}
	for _, window := range []int{5, 300, 5000} {
		finders(t, window, func(t *testing.T, m finder, find func([]byte, int) int) {
			for pos, k := 0, 0; pos < len(data); k++ {
				if d := find(data, pos); d > 0 && (d > window || data[pos] != data[pos-d]) {
					t.Fatalf("window %d, position %d: distance %d", window, pos, d)
				}
				pos += 1 + k%11*k%13
				if k%5 == 0 {
					pos += k % 97 * (k % 7)
					m.Skip(pos)
				}
			}
		})
	}
}

// A position too close to the end waits for more data.
func TestFinderHoldsBack(t *testing.T) {
	finders(t, 0, func(t *testing.T, m finder, find func([]byte, int) int) {
		find(haystack[:12], 11)
		if m.Next() > 10 {
			t.Errorf("next %d", m.Next())
		}
		if d := find(haystack, 40); d != 30 {
			t.Errorf("distance %d", d)
		}
	})
}

func TestFinderSettingsForget(t *testing.T) {
	chain := lzmacore.HashChain{}
	tree := lzmacore.BinaryTree{}
	chain.Insert(haystack, 20)
	tree.Insert(haystack, 20, -1)
	chain.NiceLength, tree.NiceLength = 16, 16
	a, _ := chain.Find(haystack, 0, -1, nil)
	b, _ := tree.Find(haystack, 0, -1, nil)
	if len(a) != 0 || len(b) != 0 || chain.Next() != 1 || tree.Next() != 1 {
		t.Errorf("matches %v and %v, next %d and %d", a, b, chain.Next(), tree.Next())
	}
}
