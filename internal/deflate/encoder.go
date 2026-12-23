package deflate

import (
	"recursiveai.org/go/onearchive/flate/flatecore"
	fb "recursiveai.org/go/onearchive/internal/flatebits"

	"math/bits"
	"slices"
)

// Strategy restricts what the encoder may use.
type Strategy uint8

// The strategies.
const (
	DefaultStrategy Strategy = iota
	HuffmanOnly              // no matches
	RunLength                // matches of distance 1 only
	FixedCodes               // fixed Huffman codes or stored blocks only
)

// The levels.
const (
	NoCompression   = 0
	BestSpeed       = 1
	DefaultLevel    = 6
	BestCompression = 12
)

// segmentSize is the input parsed at a time. Matches and blocks do not cross a
// segment's end, so a segment's output depends only on it and the history, not
// on how the input arrived.
const segmentSize = 1 << 17

// segmentFor is the segment of a level. Level 0 writes one stored block per
// segment. The optimal levels take more at a time, so that a block and its code
// lengths can cover more.
func segmentFor(level int) int {
	switch {
	case level == 0:
		return 0xFFFF
	case level >= 10:
		return 4 * segmentSize
	}
	return segmentSize
}

// params are the limits of a level's search.
type params struct {
	chain  int  // candidates examined per position
	nice   int  // a match this long ends the search
	lazy   int  // shorter matches are compared with the next position's; greedy levels: longest match whose inside is indexed
	good   int  // after a match this long, search a quarter of the chain
	depth  int  // positions looked ahead: 0 is greedy
	hash3  bool // also find matches of three bytes
	passes int  // optimal parsing passes
}

var levels = [13]params{
	{},
	{}, // level 1 has a parser of its own
	{chain: 6, nice: 32, lazy: 24},
	{chain: 14, nice: 48, lazy: 48},
	{chain: 16, nice: 32, lazy: 16, good: 16, depth: 1},
	{chain: 32, nice: 64, lazy: 32, good: 16, depth: 1},
	{chain: 64, nice: 128, lazy: 128, good: 32, depth: 1},
	{chain: 96, nice: 130, lazy: 130, good: 32, depth: 1},
	{chain: 128, nice: 180, lazy: 200, good: 32, depth: 2, hash3: true},
	{chain: 256, nice: 258, lazy: 258, good: 32, depth: 2, hash3: true},
	{chain: 24, nice: 64, passes: 2},
	{chain: 64, nice: 128, passes: 3},
	{chain: 200, nice: 258, passes: 4},
}

const (
	hashBits = fb.HashBits
	// lookAhead is the bytes a position needs to be hashed and searched.
	lookAhead = 4
)

// encoder turns segments into Deflate blocks in bw.out.
type encoder struct {
	bw       blockWriter
	level    int
	strategy Strategy
	primed   bool // the history is in the index
	history  int  // how far back a match may reach into the buffer
	longest  int  // the longest a match may be
	chain    flatecore.HashChain
	tree     flatecore.BinaryTree
	opt      *optimal

	// Level 1 has an index of its own: an entry is base+i+1 for position i of
	// the buffer, so entries at or below base are stale or empty.
	fast []int32
	base int32
	high int32 // above every entry ever stored
}

// wideLevels are the levels whose search each Deflate64 level uses.
var wideLevels = [10]int{0, 2, 3, 4, 5, 6, 7, 10, 11, 12}

// configure readies the encoder for streams of a format, level and strategy.
func (e *encoder) configure(f Format, level int, s Strategy) {
	wide := f == Raw64
	e.history, e.longest = f.window(), maxMatch
	window := windowSize
	if wide {
		// Matches stop one short of the farthest distance, which has no room
		// in 16 bits.
		level = wideLevels[level]
		window, e.longest = 2*windowSize-1, wideMatch
	}
	e.level, e.strategy = level, s
	e.bw.fixedOnly, e.bw.block.Deflate64 = s == FixedCodes, wide
	if level == 0 || s == HuffmanOnly || s == RunLength {
		return
	}
	p := &levels[level]
	switch {
	case level == 1:
		if e.fast == nil {
			e.fast = make([]int32, 1<<hashBits)
		}
	case p.passes > 0:
		if e.opt == nil {
			e.opt = &optimal{h: flatecore.LengthBuilder{Fast: true}}
		}
		e.tree.Window, e.tree.NiceLength, e.tree.ShortMatches = window, p.nice, true
	default:
		e.chain.Window, e.chain.MaxLength = window, e.longest
		e.chain.NiceLength, e.chain.ShortMatches = p.nice, p.hash3
	}
}

// forget drops the history: later matches cannot reach what came before.
func (e *encoder) forget() {
	e.chain.Reset()
	e.tree.Reset()
	e.base = e.high
	e.primed = false
	if e.base > 1<<30 {
		clear(e.fast)
		e.base, e.high = 0, 0
	}
}

// slide tells the encoder that the buffer now starts n bytes further on.
func (e *encoder) slide(n int) {
	e.chain.Slide(n)
	e.tree.Slide(n)
	e.base += int32(n)
}

// segment compresses in[start:], with in[:start] as history. final marks the
// end of the stream.
func (e *encoder) segment(in []byte, start int, final bool) {
	if e.level == 0 {
		if start < len(in) {
			e.bw.WriteStored(in[start:], final)
		} else if final {
			e.bw.begin(start)
			e.bw.write(in, true)
		}
		return
	}
	if e.base > 1<<30 {
		// Keep level 1's entries from overflowing without changing what it finds.
		delta := e.base &^ (windowSize - 1)
		for i, v := range e.fast {
			e.fast[i] = max(v-delta, 0)
		}
		e.base -= delta
		e.high -= delta
	}
	e.high = max(e.high, e.base+int32(len(in))+1)
	e.bw.begin(start)
	switch {
	case e.strategy == HuffmanOnly:
	case e.strategy == RunLength:
		e.runs(in)
	case e.level == 1:
		e.quick(in, start)
	default:
		p := &levels[e.level]
		// A segment's last positions could not be hashed, or placed in the
		// tree, without the bytes now after them; they stay out, so that the
		// index does not depend on when the bytes arrived. Only a new history
		// is indexed here.
		if p.passes > 0 {
			if !e.primed {
				for i := range start {
					e.tree.Insert(in[:start], i, p.chain)
				}
			}
			e.tree.Skip(start)
			e.parseOptimal(in, start, p)
		} else {
			if !e.primed {
				e.chain.Skip(start - e.history)
				for i := e.chain.Next(); i < start; i++ {
					e.chain.Insert(in[:start], i)
				}
			}
			e.chain.Skip(start)
			e.parse(in, start, p)
		}
	}
	e.primed = true
	e.bw.literals(in, len(in))
	e.bw.write(in, final)
}

// runs finds repeats of the previous byte.
func (e *encoder) runs(in []byte) {
	for i := max(e.bw.pos, 1); i < len(in); {
		if in[i] != in[i-1] {
			i++
			continue
		}
		n := fb.MatchLen(in, i-1, i, min(maxMatch, len(in)-i))
		if n >= 3 {
			e.bw.literals(in, i)
			e.bw.match(in, n, 1)
		}
		i += n
	}
}

// step is how far to jump from a position without a match, after n jumps'
// worth of them. It is bounded, and varies with the content, so that two copies
// of the same data fall into step and the later one is found.
func step(n int, c byte) int {
	n = min(n, 32)
	return 1 + n - int(c)&min(n, 7)
}

// quick is level 1: one candidate per hash, taken greedily, with ever longer
// steps through data that does not repeat.
func (e *encoder) quick(in []byte, start int) {
	tab := (*[1 << hashBits]int32)(e.fast)
	base := e.base
	if !e.primed {
		for i := 0; i+lookAhead <= start; i++ {
			tab[fb.Hash4(fb.Load32(in, i))] = base + int32(i) + 1
		}
	}
	end := len(in)
	lit := start
	for i := start; i+lookAhead <= end; {
		v := fb.Load32(in, i)
		h := fb.Hash4(v)
		cand := tab[h]
		tab[h] = base + int32(i) + 1
		c := int(cand - base - 1)
		if cand <= base || c >= i || i-c > windowSize || fb.Load32(in, c) != v {
			i += step((i-lit)>>5, byte(h))
			if i-e.bw.pos >= checkItems {
				e.bw.literals(in, min(i, end))
			}
			continue
		}
		// Back over bytes not yet given to the block.
		for i > e.bw.pos && c > 0 && in[i-1] == in[c-1] {
			i, c = i-1, c-1
		}
		n := fb.MatchLen(in, c, i, min(maxMatch, end-i))
		e.bw.literals(in, i)
		e.bw.match(in, n, i-c)
		i += n
		lit = i
		if i+lookAhead <= end {
			tab[fb.Hash4(fb.Load32(in, i-1))] = base + int32(i-1) + 1
		}
	}
}

// score ranks matches: a nearer one costs fewer bits.
func score(length, dist int) int { return 4*length - bits.Len(uint(dist)) }

// parse is the greedy and lazy parser over hash chains.
func (e *encoder) parse(in []byte, start int, p *params) {
	end := len(in)
	misses, last := 0, 0
	for i := start; i+lookAhead <= end; {
		chain := p.chain
		if p.good > 0 && last >= p.good {
			chain >>= 2
		}
		// configure keeps the finders' settings in range, so here and below they
		// have no error to report.
		l, d, _ := e.chain.FindLongest(in, i, chain)
		if l == 0 {
			last = 0
			misses++
			i++
			// Through a long stretch without a match, search less often.
			if misses > 16 && e.level <= 7 {
				i = min(i+step((misses-16)/256, in[i-1])-1, end)
				e.chain.Skip(i)
			}
			if i-e.bw.pos >= checkItems {
				e.bw.literals(in, i)
			}
			continue
		}
		misses = 0
		for p.depth > 0 && l < p.lazy && i+1+lookAhead <= end {
			chain := p.chain
			if p.good > 0 && l >= p.good {
				chain >>= 2
			}
			if l2, d2, _ := e.chain.FindLongest(in, i+1, chain); l2 >= l && score(l2, d2) > score(l, d)+1 {
				i, l, d = i+1, l2, d2
				continue
			}
			if p.depth > 1 && i+2+lookAhead <= end {
				if l2, d2, _ := e.chain.FindLongest(in, i+2, chain); l2 > l && score(l2, d2) > score(l, d)+4 {
					i, l, d = i+2, l2, d2
					continue
				}
			}
			break
		}
		// Take back what a jump passed over.
		for l < e.longest && i > e.bw.pos && i > d && in[i-1] == in[i-1-d] {
			i, l = i-1, l+1
		}
		e.bw.literals(in, i)
		e.bw.match(in, l, d)
		last = l
		from := i + 1
		i += l
		if p.depth == 0 && l > p.lazy {
			// Every other position of a long match is enough to find it again.
			for j := max(from, e.chain.Next()); j < i-4; j += 2 {
				e.chain.Skip(j)
				e.chain.Insert(in, j)
			}
			from = i - 4
			e.chain.Skip(from)
		}
		for j := max(from, e.chain.Next()); j < i; j++ {
			e.chain.Insert(in, j)
		}
		e.chain.Skip(i)
	}
}

// optimal is the state of levels 10 to 12.
type optimal struct {
	found    []flatecore.Match
	matches  []flatecore.Match
	first    []int32 // matches[first[i]:first[i+1]] are position i's
	cost     []int32
	choice   []flatecore.Match // length 1 is a literal
	litCost  [256]int32
	lenCost  [maxMatch + 1]int32
	wide     bool
	dstCost  [32]int32
	litFreq  [286]uint32
	distFreq [32]uint32
	litLens  [286]uint8
	distLens [32]uint8
	h        flatecore.LengthBuilder // Fast, as the block writer chooses
}

// chunkSize is the input one optimal parse covers.
const chunkSize = 1 << 15

// parseOptimal finds every match, then picks the cheapest path through them
// under a model of the code lengths, refining the model from each pass. All
// costs are whole bits.
func (e *encoder) parseOptimal(in []byte, start int, p *params) {
	o := e.opt
	o.wide = e.bw.block.Deflate64
	for at, n := start, 0; at < len(in); at += n {
		n = min(chunkSize, len(in)-at)
		o.matches, o.first = o.matches[:0], o.first[:0]
		skip := 0
		var long flatecore.Match // a Deflate64 match beyond what the tree reports
		longLength := 0
		for i := 0; i < n; i++ {
			o.first = append(o.first, int32(len(o.matches)))
			o.found, _ = e.tree.Find(in, at+i, p.chain, o.found[:0])
			if skip > 0 {
				skip--
				continue
			}
			if k := len(o.found); o.wide && k > 0 && o.found[k-1].Length == maxMatch {
				long = o.found[k-1]
				from := at + i
				if l := fb.MatchLen(in, from-int(long.Distance), from, min(e.longest, len(in)-from)); l > maxMatch {
					// Take it whole: the chunk ends before it.
					n, longLength = i, l
					break
				}
			}
			o.matches = append(o.matches, o.found...)
			if k := len(o.found); k > 0 && int(o.found[k-1].Length) >= p.nice {
				// Nothing inside a long match is considered, and the chunk
				// reaches to its end rather than cut it.
				skip = int(o.found[k-1].Length) - 1
				n = max(n, i+1+skip)
			}
		}
		o.first = append(o.first, int32(len(o.matches)))
		chunk := in[at : at+n]
		o.firstModel(chunk)
		for pass := 0; ; pass++ {
			o.path(chunk)
			if pass == p.passes-1 {
				break
			}
			o.refine(chunk)
		}
		for i := 0; i < n; {
			m := o.choice[i]
			if m.Length > 1 {
				e.bw.literals(in, at+i)
				e.bw.match(in, int(m.Length), int(m.Distance))
			}
			i += int(m.Length)
		}
		e.bw.literals(in, at+n)
		if longLength > 0 {
			e.bw.match(in, longLength, int(long.Distance))
			for i := at + n + 1; i < at+n+longLength; i++ {
				e.tree.Insert(in, i, p.chain)
			}
			n += longLength
		}
	}
}

// firstModel guesses code lengths before anything has been parsed.
func (o *optimal) firstModel(chunk []byte) {
	var freq [256]uint32
	for _, c := range chunk {
		freq[c]++
	}
	for c, f := range freq {
		o.litCost[c] = int32(min(max(bits.Len(uint(len(chunk))/uint(f+1))+1, 3), 12))
	}
	for l := 3; l <= maxMatch; l++ {
		c := fb.LengthSym[l-3]
		o.lenCost[l] = 7 + int32(fb.LenExtra[c])
	}
	for c := range o.dstCost {
		o.dstCost[c] = 5 + int32(fb.DstExtra[c])
	}
	o.priceLongest()
}

// path picks, from the end backwards, the cheapest step at every position.
func (o *optimal) path(chunk []byte) {
	n := len(chunk)
	o.cost = slices.Grow(o.cost[:0], n+1)[:n+1]
	o.choice = slices.Grow(o.choice[:0], n)[:n]
	o.cost[n] = 0
	for i := n - 1; i >= 0; i-- {
		best := o.litCost[chunk[i]] + o.cost[i+1]
		pick := flatecore.Match{Length: 1}
		l := 3
		for _, m := range o.matches[o.first[i]:o.first[i+1]] {
			ds := o.dstCost[fb.DistSym(int(m.Distance))]
			for top := min(int(m.Length), n-i); l <= top; l++ {
				if c := ds + o.lenCost[l] + o.cost[i+l]; c < best {
					best, pick = c, flatecore.Match{Length: uint16(l), Distance: m.Distance}
				}
			}
		}
		o.cost[i], o.choice[i] = best, pick
	}
}

// refine takes the code lengths the last path would get as the next costs.
func (o *optimal) refine(chunk []byte) {
	clear(o.litFreq[:])
	clear(o.distFreq[:])
	for i := 0; i < len(chunk); {
		m := o.choice[i]
		if m.Length == 1 {
			o.litFreq[chunk[i]]++
		} else {
			o.litFreq[257+int(fb.LengthSym[m.Length-3])]++
			o.distFreq[fb.DistSym(int(m.Distance))]++
		}
		i += int(m.Length)
	}
	o.litFreq[256] = 1
	// These frequencies are of one chunk, well within the builder.
	_ = o.h.Build(o.litLens[:], o.litFreq[:], fb.MaxBits)
	_ = o.h.Build(o.distLens[:], o.distFreq[:], fb.MaxBits)
	// A symbol not used yet is dear, not impossible.
	price := func(l uint8, unused int32) int32 {
		if l == 0 {
			return unused
		}
		return int32(l)
	}
	for c := range o.litCost {
		o.litCost[c] = price(o.litLens[c], 13)
	}
	for l := 3; l <= maxMatch; l++ {
		c := fb.LengthSym[l-3]
		o.lenCost[l] = price(o.litLens[257+int(c)], 13) + int32(fb.LenExtra[c])
	}
	for c := range o.dstCost {
		o.dstCost[c] = price(o.distLens[c], 11) + int32(fb.DstExtra[c])
	}
	o.priceLongest()
}

// priceLongest adds the 16 extra bits that Deflate64 spends on a length of 258.
func (o *optimal) priceLongest() {
	if o.wide {
		o.lenCost[maxMatch] += 16
	}
}
