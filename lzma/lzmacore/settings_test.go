package lzmacore_test

import (
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

func TestFinderSettings(t *testing.T) {
	data := []byte("abcabcabc")
	const most = lzmacore.MaxDictionarySize
	// Each row changes one setting of a finder that is otherwise all defaults.
	for _, c := range []struct {
		name                                string
		hashBytes, window, hashWindow, nice int
		chain, tree                         bool // accepted
	}{
		{"defaults", 0, 0, 0, 0, true, true},
		{"hash bytes 1", 1, 0, 0, 0, false, false},
		{"hash bytes 2", 2, 0, 0, 0, false, true},
		{"hash bytes 3", 3, 0, 0, 0, true, true},
		{"hash bytes 4", 4, 0, 0, 0, true, true},
		{"hash bytes 5", 5, 0, 0, 0, false, false},
		{"hash bytes -1", -1, 0, 0, 0, false, false},
		{"window -1", 0, -1, 0, 0, false, false},
		{"window 1", 0, 1, 0, 0, true, true},
		{"window over", 0, most + 1, 0, 0, false, false},
		{"hash window -1", 0, 0, -1, 0, false, false},
		{"hash window 1", 0, 0, 1, 0, true, true},
		{"hash window over", 0, 0, most + 1, 0, false, false},
		{"nice -1", 0, 0, 0, -1, false, false},
		{"nice 1", 0, 0, 0, 1, false, false},
		{"nice under the bytes hashed", 0, 0, 0, 3, false, false},
		{"nice 4", 0, 0, 0, 4, true, true},
		{"nice 3 of 3", 3, 0, 0, 3, true, true},
		{"nice 2 of 3", 3, 0, 0, 2, false, false},
		{"nice 273", 0, 0, 0, 273, true, true},
		{"nice 274", 0, 0, 0, 274, false, false},
	} {
		chain := lzmacore.HashChain{HashBytes: c.hashBytes, Window: c.window, HashWindow: c.hashWindow, NiceLength: c.nice}
		_, err := chain.Find(data, 3, -1, nil)
		checkSetting(t, c.name+", chain Find", err, c.chain)
		checkSetting(t, c.name+", chain Insert", chain.Insert(data, 4), c.chain)
		tree := lzmacore.BinaryTree{HashBytes: c.hashBytes, Window: c.window, HashWindow: c.hashWindow, NiceLength: c.nice}
		_, err = tree.Find(data, 3, -1, nil)
		checkSetting(t, c.name+", tree Find", err, c.tree)
		checkSetting(t, c.name+", tree Insert", tree.Insert(data, 4, -1), c.tree)
	}
	// The smallest nice length of a two-byte tree.
	tree := lzmacore.BinaryTree{HashBytes: 2, NiceLength: 2}
	checkSetting(t, "nice 2 of 2", tree.Insert(data, 0, -1), true)
}

func TestFinderDepth(t *testing.T) {
	data := []byte("abcabcabc")
	for depth, ok := range map[int]bool{-2: true, -1: true, 0: false, 1: true} {
		var chain lzmacore.HashChain
		var tree lzmacore.BinaryTree
		_, err := chain.Find(data, 3, depth, nil)
		checkSetting(t, "chain depth", err, ok)
		_, err = tree.Find(data, 3, depth, nil)
		checkSetting(t, "tree depth", err, ok)
		checkSetting(t, "tree Insert depth", tree.Insert(data, 4, depth), ok)
	}
}

func TestConfigNiceLength(t *testing.T) {
	for finder, least := range map[lzmacore.MatchFinder]int{
		lzmacore.HC3: 3, lzmacore.HC4: 4, lzmacore.BT2: 2, lzmacore.BT3: 3, lzmacore.BT4: 4,
	} {
		for nice, ok := range map[int]bool{least - 1: false, least: true, 273: true, 274: false} {
			_, err := lzmacore.NewEncoder(lzmacore.Config{MatchFinder: finder, NiceLength: nice})
			checkSetting(t, "encoder nice length", err, ok)
		}
	}
}

func checkSetting(t *testing.T, name string, err error, ok bool) {
	t.Helper()
	if ok && err != nil || !ok && !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("%s: accepted should be %v, got %v", name, ok, err)
	}
}
