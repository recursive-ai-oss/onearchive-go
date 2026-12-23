package brotli

import (
	"math/bits"
	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// qualityParams says what each quality does.
type qualityParams struct {
	blockBits int // meta-blocks hold this much input

	// Greedy and lazy parses.
	hashBytes int
	hashBits  int
	chained   bool
	depth     int
	lazy      int // positions a match is put off for a better one
	skip      int // misses speed the search up by 1 per 1<<skip literals
	nice      int // a match this long ends the search
	rowBits   int // a rowTable of 1<<rowBits rows finds the matches
	enough    int // a match this long is not put off

	// The shortest-path parse, which uses depth and nice too.
	passes int

	fast bool // the encoder of fast.go

	words  int // dictionary search: 0 none, 1 plain words, 2 all transforms
	writer writerParams
}

var qualities = [MaxQuality + 1]qualityParams{
	{blockBits: 17, hashBytes: fastHashBytes, hashBits: fastHashBits, fast: true},
	{blockBits: 16, hashBytes: 5, hashBits: 17, depth: 1, skip: 6, nice: 64},
	{blockBits: 17, hashBytes: 5, rowBits: 14, depth: 1, skip: 6, nice: 64},
	{blockBits: 17, hashBytes: 6, rowBits: 15, depth: 4, skip: 6, nice: 64},
	{blockBits: 17, hashBytes: 6, rowBits: 15, depth: 3, lazy: 1, skip: 6, nice: 96, enough: 24, writer: writerParams{contexts: 2, guessMode: true, distParams: true}},
	{blockBits: 20, hashBytes: 5, rowBits: 16, depth: 12, lazy: 1, skip: 8, nice: 128, enough: 64, words: 1, writer: writerParams{split: true, contexts: 2, distParams: true}},
	{blockBits: 20, hashBytes: 4, hashBits: 18, chained: true, depth: 32, lazy: 1, skip: 9, nice: 128, words: 1, writer: writerParams{split: true, contexts: 2, distParams: true}},
	{blockBits: 20, hashBytes: 4, hashBits: 18, chained: true, depth: 64, lazy: 2, skip: 10, nice: 192, words: 1, writer: writerParams{split: true, contexts: 2, distParams: true}},
	{blockBits: 20, hashBytes: 4, hashBits: 18, chained: true, depth: 128, lazy: 2, skip: 12, nice: 256, words: 1, writer: writerParams{split: true, contexts: 2, distParams: true}},
	{blockBits: 20, hashBytes: 4, hashBits: 18, chained: true, depth: 256, lazy: 2, skip: 14, nice: 325, words: 1, writer: writerParams{split: true, contexts: 4, distParams: true}},
	{blockBits: 20, depth: 64, nice: 150, passes: 1, words: 2, writer: writerParams{split: true, contexts: 4, distParams: true}},
	{blockBits: 20, depth: 128, nice: 325, passes: 2, words: 2, writer: writerParams{split: true, contexts: 4, distParams: true}},
}

// encoder compresses one stream, block by block.
type encoder struct {
	params  *qualityParams
	quality int
	wbits   int
	window  int // the largest backward distance
	mode    Mode

	w    brotlibits.Writer
	ring distanceRing // as the decoder will have it

	chain  hashChain
	rows   rowTable
	tree   binaryTree
	parser optimalParser
	cmds   []command
	blocks blockWriter
	fast   fastEncoder
}

// reset starts a new stream, keeping memory.
func (e *encoder) reset(c *writerConfig, quality int) {
	e.params, e.quality = &qualities[quality], quality
	e.wbits = c.windowBits
	if c.sizeHint > 0 {
		for e.wbits > MinWindowBits && int64(1)<<(e.wbits-2) >= c.sizeHint {
			e.wbits--
		}
	}
	e.window = 1<<e.wbits - 16
	e.mode = c.mode
	e.ring = initialRing
	e.w = brotlibits.Writer{Out: e.w.Out[:0]}
	if e.params.passes > 0 {
		e.tree.init(e.wbits, e.params.nice, e.params.depth)
		e.tree.reset()
	} else if e.params.rowBits > 0 {
		e.rows.init(e.params.hashBytes, e.params.rowBits)
		e.rows.reset()
	} else {
		e.chain.init(e.params.hashBytes, e.params.hashBits, e.wbits, e.params.chained)
		e.chain.reset()
	}
}

// slide notes that the caller dropped the first n bytes of its buffer.
func (e *encoder) slide(n int) {
	if e.params.passes > 0 {
		e.tree.slideBy(n)
	} else if e.params.rowBits > 0 {
		e.rows.slideBy(n)
	} else {
		e.chain.slideBy(n)
	}
}

// header writes WBITS (RFC 7932 9.1).
func (e *encoder) header() {
	switch w := uint32(e.wbits); {
	case w == 16:
		e.w.Put(1, 0)
	case w == 17:
		e.w.Put(7, 1)
	case w > 17:
		e.w.Put(4, 1|(w-17)<<1)
	default:
		e.w.Put(7, 1|(w-8)<<4)
	}
}

// block writes data[start:] as one meta-block. data[:start] is the history, at
// least a window of it unless the stream is shorter.
func (e *encoder) block(data []byte, start int, last bool) {
	if start == len(data) {
		if last {
			writeEmptyLast(&e.w)
		}
		return
	}
	base := 0
	if p := e.params; p.passes > 0 {
		base = e.tree.base
		e.tree.used = len(data)
		e.parser.collect(&e.tree, data, start, e.window)
		e.parser.defaultCosts(data[start:])
		for pass := range p.passes {
			if pass > 0 {
				e.parser.costsFrom(data, start, e.cmds, e.ring, base, e.window)
			}
			e.cmds = e.parser.path(e.cmds[:0], data, start, e.ring, base, e.window, p.nice)
		}
	} else if p.fast {
		e.chain.used = len(data)
	} else if p.rowBits > 0 {
		base = e.rows.base
		e.rows.used = len(data)
		e.cmds = e.parseRows(e.cmds[:0], data, start)
	} else {
		base = e.chain.base
		e.chain.used = len(data)
		e.cmds = e.parse(e.cmds[:0], data, start)
	}

	from, ring := e.w.State(), e.ring
	begin := e.w.Len()
	if e.params.fast {
		e.parseFast(data, start)
		e.writeFast(data, start, last)
	} else {
		e.blocks.write(&e.w, data, start, e.cmds, &e.ring, int64(base), int64(e.window), e.params.writer, e.mode, last)
	}
	// Store the block as it is if that is shorter.
	size := len(data) - start
	header := 4 + 4*max(4, (bits.Len32(uint32(size-1))+3)/4)
	raw := (begin+header+7)&^7 + 8*size - begin
	if e.w.Len()-begin > raw {
		e.w.Rewind(from)
		e.ring = ring
		writeUncompressed(&e.w, data[start:], last)
	} else if last {
		e.w.Align()
	}
}

// matchScore weighs the bytes a copy saves against the bits its distance
// takes, in 1/16 bit.
func matchScore(cover int, cost int) int { return cover*90 - cost }

func newDistanceCost(dist uint32) int { return 224 + 16*(bits.Len32(dist)-1) }

// parse appends the commands of data[start:], choosing matches greedily or,
// with a little patience, lazily.
func (e *encoder) parse(cmds []command, data []byte, start int) []command {
	p := e.params
	m := &e.chain
	// Enter the positions at the end of the block before, which now have the
	// bytes their hash needs.
	for i := max(start-7, m.next); i < start && i+8 <= len(data); i++ {
		m.insert(data, i)
		m.next = i + 1
	}
	ring := e.ring
	n := len(data)
	i, literals := start, start
	for i < n {
		best, score := e.search(data, i, &ring)
		if score <= 0 {
			i += skipStep((i-literals)>>p.skip, data[i])
			continue
		}
		for wait := 0; wait < p.lazy && best.cover < 64 && i+1 < n; wait++ {
			next, nextScore := e.search(data, i+1, &ring)
			if nextScore <= score+90 {
				break
			}
			i++
			best, score = next, nextScore
		}
		cmds = append(cmds, command{uint32(i - literals), best.cover, best.length, best.dist})
		if int(best.dist) <= min(e.window, m.base+i) && best.dist != ring[0] {
			ring.push(best.dist)
		}
		end := i + int(best.cover)
		// Enter what the copy covers; the fast qualities only its ends.
		for j := max(i+1, m.next); j < end && j+8 <= n; j++ {
			if e.quality < 4 && j > i+1 && j < end-2 {
				if j = end - 2; j+8 > n {
					break
				}
			}
			m.insert(data, j)
			m.next = j + 1
		}
		i, literals = end, end
	}
	if literals < n {
		cmds = append(cmds, command{insert: uint32(n - literals)})
	}
	return cmds
}

// skipStep is how far to go on from a position without a copy, after n steps'
// worth of literals. It is bounded, and varies with the content, so that two
// copies of the same data fall into step and the later one is found.
func skipStep(n int, c byte) int {
	n = min(n, 32)
	return 1 + n - int(c)&min(n, 7)
}

// search returns the best copy for data[i:] and its score, and enters i.
func (e *encoder) search(data []byte, i int, ring *distanceRing) (best match, score int) {
	p := e.params
	m := &e.chain
	maxDist := min(e.window, m.base+i)
	rest := data[i:]
	consider := func(cover int, dist uint32, cost int) {
		if s := matchScore(cover, cost); s > score {
			best, score = match{uint32(cover), uint32(cover), dist}, s
		}
	}
	recent := len(ring)
	if e.quality < 4 {
		recent = 1
	}
	for k, d := range ring[:recent] {
		if int(d) <= maxDist {
			if l := matchLength(data[i-int(d):], rest); l >= 2+min(k, 1) {
				cost := 144
				if k > 0 {
					cost = 200
				}
				consider(l, d, cost)
			}
		}
	}
	if len(rest) >= 8 && i >= m.next {
		current := m.insert(data, i)
		m.next = i + 1
		longest := 3
		c := int(int32(current - m.off))
		for depth := p.depth; depth > 0 && c >= 0 && c < i && i-c <= maxDist && longest < len(rest); depth-- {
			// Only a longer match than the last is of interest.
			if data[c+longest] == rest[longest] {
				if l := matchLength(data[c:], rest); l > longest {
					longest = l
					consider(l, uint32(i-c), newDistanceCost(uint32(i-c)))
					if l >= p.nice {
						break
					}
				}
			}
			if !p.chained {
				break
			}
			previous := int(int32(m.chain[(m.base+c)&m.mask] - m.off))
			if previous >= c {
				break
			}
			c = previous
		}
	}
	if p.words > 0 && best.cover < 12 && len(rest) >= 4 {
		if w := findWord(rest, maxDist, p.words > 1); w.cover > best.cover {
			if s := matchScore(int(w.cover), newDistanceCost(w.dist)); s > score {
				best, score = w, s
			}
		}
	}
	return best, score
}
