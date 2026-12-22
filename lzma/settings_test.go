package lzma_test

import (
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
)

func TestSettingsRanges(t *testing.T) {
	type row struct {
		name string
		opts []lzma.WriterOption
		ok   bool
	}
	rows := []row{
		{"mode 0", []lzma.WriterOption{lzma.WithMode(0)}, true},
		{"mode fast", []lzma.WriterOption{lzma.WithMode(lzma.ModeFast)}, true},
		{"mode normal", []lzma.WriterOption{lzma.WithMode(lzma.ModeNormal)}, true},
		{"mode 3", []lzma.WriterOption{lzma.WithMode(3)}, false},
	}
	for finder, least := range map[lzma.MatchFinder]int{
		lzma.HashChain3: 3, lzma.HashChain4: 4, lzma.BinaryTree2: 2, lzma.BinaryTree3: 3, lzma.BinaryTree4: 4,
	} {
		for nice, ok := range map[int]bool{least - 1: false, least: true, 273: true, 274: false} {
			rows = append(rows, row{"nice length", []lzma.WriterOption{lzma.WithMatchFinder(finder), lzma.WithNiceLength(nice)}, ok})
		}
	}
	for _, r := range rows {
		_, err := lzma.ResolveSettings(6, r.opts...)
		if r.ok && err != nil || !r.ok && !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: accepted should be %v, got %v", r.name, r.ok, err)
		}
	}
}
