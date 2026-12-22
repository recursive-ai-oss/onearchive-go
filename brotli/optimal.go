package brotli

import (
	"math"
	"recursiveai.org/go/onearchive/internal/brotlibits"
	"slices"
)

// The parse of qualities 10 and 11: the cheapest path through the block, each
// step a literal or a copy, priced from the symbols of the pass before.

type node struct {
	cost   uint32 // of the cheapest way here, in 1/256 bit
	cover  uint32 // bytes of the copy that arrives here; 0 for a literal
	length uint32 // its coded length
	dist   uint32
	insert uint32 // literals since the last copy
	ring   distanceRing
}

type optimalParser struct {
	cands   []match
	index   []int // cands[index[i]:index[i+1]] are those of byte i
	nodes   []node
	literal [256]uint32
	command [brotlibits.MaxAlphabet]uint32
	dist    [64]uint32 // distance symbols with NPOSTFIX and NDIRECT zero
}

// collect finds the candidates of every byte of data[start:].
func (o *optimalParser) collect(t *binaryTree, data []byte, start int, window int) {
	n := len(data) - start
	o.index = slices.Grow(o.index[:0], n+1)[:n+1]
	if o.cands == nil {
		o.cands = make([]match, 0, 4096)
	}
	o.cands = o.cands[:0]
	skip := 0
	for i := range n {
		o.index[i] = len(o.cands)
		p := start + i
		if p < skip {
			continue // inside a long match; the tree catches up later
		}
		maxDist := min(window, t.base+p)
		o.cands = t.find(data, p, maxDist, o.cands)
		longest := 0
		if len(o.cands) > o.index[i] {
			longest = int(o.cands[len(o.cands)-1].cover)
		}
		if longest < 16 && p+4 <= len(data) {
			if w := findWord(data[p:], maxDist, true); int(w.cover) > longest {
				o.cands = append(o.cands, w)
			}
		}
		if longest >= t.nice {
			skip = p + longest
		}
	}
	o.index[n] = len(o.cands)
}

// defaultCosts prices the first pass from the bytes of the block alone.
func (o *optimalParser) defaultCosts(block []byte) {
	var h [256]uint32
	for _, b := range block {
		h[b]++
	}
	symbolCosts(o.literal[:], h[:])
	for s := range o.command {
		// Shorter lengths are the more common.
		o.command[s] = uint32(7*costOne + (s>>3&7+s&7)*costOne/3)
	}
	for s := range o.dist {
		o.dist[s] = 5 * costOne
		if s < 16 {
			o.dist[s] = 4 * costOne
		}
	}
	o.dist[0] = 2 * costOne
}

// costsFrom prices the next pass from the commands of this one.
func (o *optimalParser) costsFrom(data []byte, start int, cmds []command, ring distanceRing, base, window int) {
	var lit [256]uint32
	var cmd [brotlibits.MaxAlphabet]uint32
	var dist [64]uint32
	pos := start
	for _, c := range cmds {
		for _, b := range data[pos : pos+int(c.insert)] {
			lit[b]++
		}
		pos += int(c.insert)
		ic := insertCode(c.insert)
		if c.copy == 0 {
			cmd[commandSymbol(ic, 0, true)]++
			continue
		}
		code := ring.shortCode(c.dist)
		sym := commandSymbol(ic, copyCode(c.length), code == 0)
		cmd[sym]++
		if sym >= 128 {
			s := code
			if s < 0 {
				s, _, _ = distanceSymbol(c.dist, 0, 0)
			}
			dist[s]++
		}
		if code != 0 && int(c.dist) <= min(window, base+pos) {
			ring.push(c.dist)
		}
		pos += int(c.copy)
	}
	symbolCosts(o.literal[:], lit[:])
	symbolCosts(o.command[:], cmd[:])
	symbolCosts(o.dist[:], dist[:])
}

const unreached = math.MaxUint32

// path appends to cmds the cheapest commands for data[start:].
func (o *optimalParser) path(cmds []command, data []byte, start int, ring distanceRing, base, window, nice int) []command {
	n := len(data) - start
	o.nodes = slices.Grow(o.nodes[:0], n+1)[:n+1]
	for i := range o.nodes {
		o.nodes[i].cost = unreached
	}
	o.nodes[0] = node{ring: ring}
	for i := 0; i < n; i++ {
		from := &o.nodes[i]
		if from.cost == unreached {
			continue
		}
		p := start + i
		if c := from.cost + o.literal[data[p]]; c < o.nodes[i+1].cost {
			o.nodes[i+1] = node{cost: c, insert: from.insert + 1, ring: from.ring}
		}
		maxDist := min(window, base+p)
		ic := insertCode(from.insert)
		paid := from.cost + uint32(insertExtra[ic])*costOne
		longest := 0

		// try relaxes the copies of the lengths lo to hi.
		try := func(lo, hi, length int, dist uint32, code int) {
			distCost := uint32(0)
			if code >= 0 {
				distCost = o.dist[code&63]
			} else {
				s, nbits, _ := distanceSymbol(dist, 0, 0)
				distCost = o.dist[s&63] + uint32(nbits)*costOne
			}
			for cover := lo; cover <= hi; cover++ {
				coded := cover
				if length != 0 {
					coded = length
				}
				cc := copyCode(uint32(coded))
				sym := commandSymbol(ic, cc, code == 0)
				cost := paid + o.command[sym] + uint32(copyExtra[cc])*costOne
				if sym >= 128 {
					cost += distCost
				}
				if to := &o.nodes[i+cover]; cost < to.cost {
					*to = node{cost: cost, cover: uint32(cover), length: uint32(coded), dist: dist, ring: from.ring}
					if code != 0 && int(dist) <= maxDist {
						to.ring.push(dist)
					}
				}
			}
			longest = max(longest, hi)
		}

		// The last distances, and the last one a byte to either side.
		for code, d := range [6]uint32{from.ring[0], from.ring[1], from.ring[2], from.ring[3], from.ring[0] - 1, from.ring[0] + 1} {
			if d == 0 || int(d) > maxDist {
				continue
			}
			if l := matchLength(data[p-int(d):], data[p:]); l >= 2 {
				lo := 2
				if l >= nice {
					lo = l
				}
				try(lo, l, 0, d, code)
			}
		}
		previous := 1
		for _, m := range o.cands[o.index[i]:o.index[i+1]] {
			cover := int(m.cover)
			code := from.ring.shortCode(m.dist)
			if int(m.dist) > maxDist { // a dictionary word
				try(cover, cover, int(m.length), m.dist, code)
				continue
			}
			lo := previous + 1
			if cover >= nice {
				lo = cover
			}
			try(lo, cover, 0, m.dist, code)
			previous = cover
		}
		if longest >= nice {
			i += longest - 1
		}
	}

	// Walk back from the end.
	first := len(cmds)
	tail := uint32(0)
	for j := n; j > 0; {
		at := &o.nodes[j]
		if at.cover == 0 {
			if len(cmds) == first {
				tail++
			} else {
				cmds[len(cmds)-1].insert++
			}
			j--
			continue
		}
		cmds = append(cmds, command{copy: at.cover, length: at.length, dist: at.dist})
		j -= int(at.cover)
	}
	slices.Reverse(cmds[first:])
	if tail > 0 {
		cmds = append(cmds, command{insert: tail})
	}
	return cmds
}
