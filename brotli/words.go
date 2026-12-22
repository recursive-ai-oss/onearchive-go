package brotli

import (
	"bytes"
	"encoding/binary"
	"recursiveai.org/go/onearchive/internal/brotlibits"
	"sync"
)

// The encoder's index of the static dictionary.
const wordHashBits = 15

type wordRef struct {
	index  uint16
	length uint8
}

// Word shapes a transform can produce from the input's point of view.
const (
	shapePlain       = iota // identity and omit-last transforms
	shapeCapitalized        // ferment first
	shapeUpper              // ferment all
	numShapes
)

type prefixGroup struct {
	prefix string
	ids    [numShapes][]int
}

var wordIndex struct {
	once   sync.Once
	bucket [][]wordRef
	groups []prefixGroup // the group of the empty prefix is first
}

func wordHash(v uint32) uint32 { return v * hashMultiplier4 >> (32 - wordHashBits) }

func buildWordIndex() {
	wordIndex.bucket = make([][]wordRef, 1<<wordHashBits)
	for n := brotlibits.MinWordLength; n <= brotlibits.MaxWordLength; n++ {
		for i := range 1 << brotlibits.WordBits[n] {
			at := brotlibits.WordOffset[n] + i*n
			h := wordHash(binary.LittleEndian.Uint32([]byte(brotlibits.Dictionary[at : at+4])))
			wordIndex.bucket[h] = append(wordIndex.bucket[h], wordRef{uint16(i), uint8(n)})
		}
	}
	groups := []prefixGroup{{}}
	for id, t := range brotlibits.Transforms {
		shape := shapePlain
		switch {
		case t.Kind == brotlibits.KindFermentFirst:
			shape = shapeCapitalized
		case t.Kind == brotlibits.KindFermentAll:
			shape = shapeUpper
		case t.Kind >= brotlibits.KindOmitFirst1 && t.Kind < brotlibits.KindOmitLast1:
			continue // rarely of use
		}
		g := 0
		for g < len(groups) && groups[g].prefix != t.Prefix {
			g++
		}
		if g == len(groups) {
			groups = append(groups, prefixGroup{prefix: t.Prefix})
		}
		groups[g].ids[shape] = append(groups[g].ids[shape], id)
	}
	wordIndex.groups = groups
}

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

// findWord returns the dictionary word, transformed, that covers the most of
// data, with its distance given that maxDist is the farthest real one. With
// all false only the untransformed words and their suffixed forms are tried.
func findWord(data []byte, maxDist int, all bool) (best match) {
	wordIndex.once.Do(buildWordIndex)
	groups := wordIndex.groups
	if !all {
		groups = groups[:1]
	}
	var scratch [brotlibits.MaxTransformed]byte
	for gi := range groups {
		g := &groups[gi]
		if len(data) < len(g.prefix)+4 || string(data[:len(g.prefix)]) != g.prefix {
			continue
		}
		q := data[len(g.prefix):]
		for shape := range numShapes {
			if len(g.ids[shape]) == 0 || shape != shapePlain && !all {
				continue
			}
			key := [4]byte(q[:4])
			switch shape {
			case shapeCapitalized:
				if lowerByte(key[0]) == key[0] {
					continue
				}
				key[0] = lowerByte(key[0])
			case shapeUpper:
				if lowerByte(key[0]) == key[0] || lowerByte(key[1]) == key[1] {
					continue
				}
				for i := range key {
					key[i] = lowerByte(key[i])
				}
			}
			for _, ref := range wordIndex.bucket[wordHash(binary.LittleEndian.Uint32(key[:]))] {
				n := int(ref.length)
				at := brotlibits.WordOffset[n] + int(ref.index)*n
				word := brotlibits.Dictionary[at : at+n]
				// How much of the word the input spells.
				same := 0
				for same < n && same < len(q) {
					c := q[same]
					if shape == shapeUpper || shape == shapeCapitalized && same == 0 {
						c = lowerByte(c)
					}
					if c != word[same] {
						break
					}
					same++
				}
				if same < 4 {
					continue
				}
				for _, id := range g.ids[shape] {
					t := &brotlibits.Transforms[id]
					kept := n
					if t.Kind >= brotlibits.KindOmitLast1 {
						kept = n - (int(t.Kind) - brotlibits.KindOmitLast1 + 1)
					}
					cover := len(g.prefix) + kept + len(t.Suffix)
					if kept > same || kept < 1 || cover < int(best.cover) || cover > len(data) {
						continue
					}
					dist := uint32(maxDist + 1 + (id<<brotlibits.WordBits[n] | int(ref.index)))
					if cover == int(best.cover) && dist >= best.dist {
						continue
					}
					if !bytes.Equal(brotlibits.AppendTransform(scratch[:0], word, id), data[:cover]) {
						continue
					}
					best = match{uint32(cover), uint32(n), dist}
				}
			}
		}
	}
	return best
}
