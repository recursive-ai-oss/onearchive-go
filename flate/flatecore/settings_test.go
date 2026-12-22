package flatecore_test

import (
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/flate/flatecore"
)

func TestFinderSettings(t *testing.T) {
	data := []byte("abcabcabcabc")
	for _, c := range []struct {
		name                    string
		window, maxLength, nice int
		chain, tree             bool // accepted
	}{
		{"defaults", 0, 0, 0, true, true},
		{"window -1", -1, 0, 0, false, false},
		{"window 1", 1, 0, 0, true, true},
		{"window 65535", 65535, 0, 0, true, true},
		{"window 65536", 65536, 0, 0, false, false},
		{"length -1", 0, -1, 0, false, false},
		{"length 1", 0, 1, 0, true, true},
		{"length 258", 0, 258, 0, true, true},
		{"length 259", 0, 259, 0, true, false},
		{"length 65538", 0, 65538, 0, true, false},
		{"length 65539", 0, 65539, 0, false, false},
		{"nice -1", 0, 0, -1, false, false},
		{"nice 1", 0, 0, 1, true, true},
		{"nice 258", 0, 0, 258, true, true},
		{"nice 259", 0, 0, 259, false, false},
		{"nice at the length", 0, 10, 10, true, true},
		{"nice over the length", 0, 10, 11, false, false},
	} {
		check := func(call string, err error, ok bool) {
			t.Helper()
			if ok && err != nil || !ok && !errors.Is(err, fs.ErrInvalid) {
				t.Errorf("%s, %s: accepted should be %v, got %v", c.name, call, ok, err)
			}
		}
		chain := flatecore.HashChain{Window: c.window, MaxLength: c.maxLength, NiceLength: c.nice}
		_, _, err := chain.FindLongest(data, 3, -1)
		check("chain FindLongest", err, c.chain)
		check("chain Insert", chain.Insert(data, 4), c.chain)
		tree := flatecore.BinaryTree{Window: c.window, MaxLength: c.maxLength, NiceLength: c.nice}
		_, err = tree.Find(data, 3, -1, nil)
		check("tree Find", err, c.tree)
		check("tree Insert", tree.Insert(data, 4, -1), c.tree)
	}
}

func TestFinderDepth(t *testing.T) {
	data := []byte("abcdabcdabcd")
	for depth, ok := range map[int]bool{-2: true, -1: true, 0: false, 1: true} {
		var chain flatecore.HashChain
		var tree flatecore.BinaryTree
		_, _, chainErr := chain.FindLongest(data, 4, depth)
		_, treeErr := tree.Find(data, 4, depth, nil)
		for _, err := range []error{chainErr, treeErr, tree.Insert(data, 5, depth)} {
			if ok && err != nil || !ok && !errors.Is(err, fs.ErrInvalid) {
				t.Errorf("depth %d: accepted should be %v, got %v", depth, ok, err)
			}
		}
	}
}

func TestSplitterSettings(t *testing.T) {
	for _, c := range []struct {
		minEntries, threshold int
		ok                    bool
	}{{-1, 0, false}, {0, 0, true}, {1, 0, true}, {0, -1, false}, {0, 1, true}, {0, 2001, true}} {
		s := flatecore.Splitter{MinEntries: c.minEntries, Threshold: c.threshold}
		_, err := s.ShouldSplit(new(flatecore.Block))
		if c.ok && err != nil || !c.ok && !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
