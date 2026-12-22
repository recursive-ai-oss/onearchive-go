package flatecore_test

import (
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/flate/flatecore"
)

// "needle42" is at 10 and again at 40.
var haystack = []byte("..........needle42abcdefghijklmnopqrstuvneedle42 and then some more")

// finders runs a test with each finder, find giving the distance of the longest
// match at pos, or 0.
func finders(t *testing.T, test func(t *testing.T, f finder, find func(data []byte, pos int) int)) {
	t.Run("chain", func(t *testing.T) {
		var m flatecore.HashChain
		test(t, &m, func(data []byte, pos int) int {
			_, d, err := m.FindLongest(data, pos, -1)
			if err != nil {
				t.Fatal(err)
			}
			return d
		})
	})
	for name, final := range map[string]bool{"tree": false, "final tree": true} {
		t.Run(name, func(t *testing.T) {
			m := flatecore.BinaryTree{Final: final, NiceLength: 8}
			test(t, &m, func(data []byte, pos int) int {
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

type finder interface {
	Next() int
	Skip(int)
	Slide(int)
}

func TestFinderIndexesPassedPositions(t *testing.T) {
	finders(t, func(t *testing.T, m finder, find func([]byte, int) int) {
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
	finders(t, func(t *testing.T, m finder, find func([]byte, int) int) {
		find(haystack, 0)
		m.Skip(20)
		m.Skip(3)
		if d := find(haystack, 40); d != 0 || m.Next() != 41 {
			t.Errorf("distance %d, next %d", d, m.Next())
		}
	})
}

// A position too close to the end waits for more data.
func TestFinderHoldsBack(t *testing.T) {
	finders(t, func(t *testing.T, m finder, find func([]byte, int) int) {
		find(haystack[:12], 11)
		if m.Next() > 10 {
			t.Errorf("next %d", m.Next())
		}
		if d := find(haystack, 40); d != 30 {
			t.Errorf("distance %d", d)
		}
	})
}

// What head3 holds of a position held back must not outlive a Reset.
func TestTreeShortMatchHeldBack(t *testing.T) {
	tree := flatecore.BinaryTree{ShortMatches: true}
	data := []byte("........abc.abc.")
	find := func(pos int) []flatecore.Match {
		found, err := tree.Find(data, pos, -1, nil)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	find(8)
	if got, want := find(12), []flatecore.Match{{Length: 3, Distance: 4}}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := find(8); len(got) != 0 {
		t.Errorf("a later position is no match: %v", got)
	}
	tree.Reset()
	if got := find(12); len(got) != 0 {
		t.Errorf("after Reset: %v", got)
	}
}

func TestFinderSettingsForget(t *testing.T) {
	chain := flatecore.HashChain{}
	tree := flatecore.BinaryTree{}
	chain.Insert(haystack, 20)
	tree.Insert(haystack, 20, -1)
	chain.NiceLength, tree.NiceLength = 16, 16
	_, d, _ := chain.FindLongest(haystack, 0, -1)
	found, _ := tree.Find(haystack, 0, -1, nil)
	if d != 0 || len(found) != 0 || chain.Next() != 1 || tree.Next() != 1 {
		t.Errorf("distance %d, matches %v, next %d and %d", d, found, chain.Next(), tree.Next())
	}
}
