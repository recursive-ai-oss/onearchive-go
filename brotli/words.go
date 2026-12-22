package brotli

import (
	"bytes"
	"encoding/binary"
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
	for n := minWordLength; n <= maxWordLength; n++ {
		for i := range 1 << wordBits[n] {
			at := wordOffset[n] + i*n
			h := wordHash(binary.LittleEndian.Uint32([]byte(dictionary[at : at+4])))
			wordIndex.bucket[h] = append(wordIndex.bucket[h], wordRef{uint16(i), uint8(n)})
		}
	}
	groups := []prefixGroup{{}}
	for id, t := range transforms {
		shape := shapePlain
		switch {
		case t.kind == kindFermentFirst:
			shape = shapeCapitalized
		case t.kind == kindFermentAll:
			shape = shapeUpper
		case t.kind >= kindOmitFirst1 && t.kind < kindOmitLast1:
			continue // rarely of use
		}
		g := 0
		for g < len(groups) && groups[g].prefix != t.prefix {
			g++
		}
		if g == len(groups) {
			groups = append(groups, prefixGroup{prefix: t.prefix})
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
	var scratch [maxTransformed]byte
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
				at := wordOffset[n] + int(ref.index)*n
				word := dictionary[at : at+n]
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
					t := &transforms[id]
					kept := n
					if t.kind >= kindOmitLast1 {
						kept = n - (int(t.kind) - kindOmitLast1 + 1)
					}
					cover := len(g.prefix) + kept + len(t.suffix)
					if kept > same || kept < 1 || cover < int(best.cover) || cover > len(data) {
						continue
					}
					dist := uint32(maxDist + 1 + (id<<wordBits[n] | int(ref.index)))
					if cover == int(best.cover) && dist >= best.dist {
						continue
					}
					if !bytes.Equal(appendTransform(scratch[:0], word, id), data[:cover]) {
						continue
					}
					best = match{uint32(cover), uint32(n), dist}
				}
			}
		}
	}
	return best
}
