// Package lzmaenc encodes LZMA and LZMA2 data. The lzma, xz and lzip packages
// are built on it.
//
// What the encoder writes depends only on the bytes, the Config and where
// flushes fall: a symbol is chosen only once everything it could depend on is
// in the window, however the data arrived.
package lzmaenc

import "encoding/binary"

// Config is what an Encoder does, with every value resolved and in range.
type Config struct {
	DictSize   uint32
	LC, LP, PB int
	Finder     MatchFinder
	Nice       int  // a match this long is taken without looking further
	Depth      int  // candidates examined per position
	Fast       bool // choose symbol by symbol, not by the cheapest path
	// Lazy is the length from which the fast parser takes a match without
	// looking at the next position.
	Lazy int
}

const (
	// horizon is how far the normal parser plans.
	horizon = 4096
	// need is the data a decision may look at.
	need = horizon + maxLen + 2
	// A chunk of LZMA2 holds at most 2 MiB of data in 64 KiB.
	chunkIn  = 2 << 20
	chunkOut = 1 << 16
	// keep is the least history in the window: a chunk that ends up stored is
	// copied from it.
	keep = 1 << 17
	// drain is the output after which the caller is given a chance to take it.
	drain = 1 << 15
)

// A symbol is coded as back and length: a literal, a repeated distance 0 to 3
// or, from 4 up, a match at the zero-based distance back-4.
const literal = -1

type node struct {
	price uint32
	from  int32
	back  int32
	state uint8
	reps  [4]uint32 // zero-based distances
}

// Encoder holds one stream. Reset prepares it; Fill and the Encode methods
// drive it.
type Encoder struct {
	cfg             Config
	lpMask, pbMask  uint32
	history, window int

	buf []byte // the window
	pos int    // next byte to code

	finder finder
	model  model
	lit    []uint16
	rc     rangeEncoder
	state  uint32
	reps   [4]uint32
	hist   int64 // bytes coded since the dictionary was reset

	prices prices
	age    int // symbols since the prices were made; -1 before they are

	matches []match
	look    []match // of pos+1, if ahead
	ahead   bool
	opt     []node
	path    []int32

	// LZMA2.
	inChunk    bool
	chunkStart int
	needDict   bool
	needProps  bool
	needState  bool
}

// Reset starts a stream.
func (e *Encoder) Reset(cfg Config) {
	e.finder.reset(cfg.Finder, cfg.DictSize, cfg.Nice, cfg.Depth, len(e.buf))
	e.cfg = cfg
	e.lpMask, e.pbMask = 1<<cfg.LP-1, 1<<cfg.PB-1
	e.history = max(int(cfg.DictSize), keep)
	e.window = e.history + min(max(int(cfg.DictSize), 1<<16), 8<<20) + need
	e.buf, e.pos = e.buf[:0], 0
	n := 0x300 << (cfg.LC + cfg.LP)
	if cap(e.lit) < n {
		e.lit = make([]uint16, n)
	}
	e.lit = e.lit[:n]
	e.rc.reset()
	e.rc.out = e.rc.out[:0]
	e.hist, e.ahead, e.inChunk = 0, false, false
	e.needDict, e.needProps, e.needState = true, true, false
	if e.matches == nil {
		e.matches, e.look = make([]match, 0, maxLen), make([]match, 0, maxLen)
	}
	if !cfg.Fast && e.opt == nil {
		e.opt = make([]node, horizon+maxLen+1)
	}
	e.resetState()
}

func (e *Encoder) resetState() {
	e.model.init()
	initProbs(e.lit)
	e.state, e.reps, e.age = 0, [4]uint32{}, -1
}

// Fill copies as much of p into the window as fits and returns how much. After
// an Encode method that was not stopped by its output, something always fits.
func (e *Encoder) Fill(p []byte) int {
	if len(e.buf) == e.window && e.pos > e.history {
		n := e.pos - e.history
		e.buf = e.buf[:copy(e.buf, e.buf[n:])]
		e.pos -= n
		e.chunkStart -= n
		e.finder.slide(n)
	}
	n := min(len(p), e.window-len(e.buf))
	if want := len(e.buf) + n; want > cap(e.buf) {
		buf := make([]byte, len(e.buf), min(max(want, 2*cap(e.buf), 1<<12), e.window))
		copy(buf, e.buf)
		e.buf = buf
	}
	e.buf = append(e.buf, p[:n]...)
	return n
}

// Prefix puts bytes, such as a header, before the output of a stream that has
// coded nothing yet.
func (e *Encoder) Prefix(p []byte) { e.rc.out = append(e.rc.out, p...) }

// Output returns what has been encoded and not discarded.
func (e *Encoder) Output() []byte { return e.rc.out }

// Discard drops the output.
func (e *Encoder) Discard() { e.rc.out = e.rc.out[:0] }

// EncodeLZMA codes a bare LZMA stream from the window, as far as the data
// allows; final says that no more will come. It reports whether it stopped
// because the output should be taken first.
func (e *Encoder) EncodeLZMA(final bool) bool {
	for {
		rest := len(e.buf) - e.pos
		if rest == 0 || !final && rest < need {
			return false
		}
		if len(e.rc.out) >= drain {
			return true
		}
		e.step(min(rest, horizon), rest)
	}
}

// FinishLZMA ends a stream that EncodeLZMA(true) has coded all of, with the end
// marker if marker is set.
func (e *Encoder) FinishLZMA(marker bool) {
	if marker {
		posState := uint32(e.hist) & e.pbMask
		e.rc.bit(&e.model.isMatch[(e.state<<4+posState)%(numStates*posStatesMax)], 1)
		e.rc.bit(&e.model.isRep[e.state%numStates], 0)
		e.rc.length(&e.model.length, 0, posState)
		e.rc.distance(&e.model, markerDist, 0)
	}
	e.rc.flush()
}

// EncodeLZMA2 codes chunks from the window and appends those that are complete
// to out. With final all of the data is coded and the chunk closed, which is
// also how a flush is done. It reports whether it stopped because out should be
// taken first.
func (e *Encoder) EncodeLZMA2(out []byte, final bool) ([]byte, bool) {
	for start := len(out); ; {
		rest := len(e.buf) - e.pos
		if !final && rest < need {
			return out, false
		}
		if rest == 0 {
			if e.inChunk {
				out = e.closeChunk(out)
			}
			return out, false
		}
		if !e.inChunk {
			if len(out)-start >= drain {
				return out, true
			}
			if e.needState {
				e.resetState()
			}
			e.rc.reset()
			e.rc.out = e.rc.out[:0]
			e.inChunk, e.chunkStart = true, e.pos
		}
		left := chunkIn - (e.pos - e.chunkStart)
		// No input byte takes 10 bytes of output, and a long match that
		// overshoots the horizon takes no more than the margin.
		budget := (chunkOut - e.rc.size() - 24) / 10
		if h := min(rest, horizon, left, budget); h > 0 {
			e.step(h, min(rest, left))
			if e.pos-e.chunkStart < chunkIn {
				continue
			}
		}
		out = e.closeChunk(out)
	}
}

func (e *Encoder) closeChunk(out []byte) []byte {
	e.rc.flush()
	e.inChunk = false
	n := e.pos - e.chunkStart
	coded := len(e.rc.out)
	header := 5
	if e.needProps {
		header = 6
	}
	if coded+header >= n+3*((n+0xFFFF)>>16) && e.chunkStart >= 0 {
		// Stored is no larger. The decoder has then not seen the state the
		// symbols left, so the next chunk resets it.
		for data := e.buf[e.chunkStart:e.pos]; len(data) > 0; {
			k := min(len(data), 1<<16)
			control := byte(2)
			if e.needDict {
				control, e.needDict = 1, false
			}
			out = append(out, control, byte((k-1)>>8), byte(k-1))
			out = append(out, data[:k]...)
			data = data[k:]
		}
		e.needState = true
	} else {
		mode := 0
		switch {
		case e.needDict:
			mode = 3
		case e.needProps:
			mode = 2
		case e.needState:
			mode = 1
		}
		out = append(out, byte(0x80|mode<<5|(n-1)>>16))
		out = binary.BigEndian.AppendUint16(out, uint16(n-1))
		out = binary.BigEndian.AppendUint16(out, uint16(coded-1))
		if mode >= 2 {
			out = append(out, byte((e.cfg.PB*5+e.cfg.LP)*9+e.cfg.LC))
		}
		out = append(out, e.rc.out...)
		e.needDict, e.needProps, e.needState = false, false, false
	}
	e.rc.out = e.rc.out[:0]
	return out
}

// step codes at least one symbol. h is how far the parser may plan and ext how
// far from here a symbol may reach.
func (e *Encoder) step(h, ext int) {
	every := 256
	if e.cfg.Fast {
		every = 2048
	}
	if e.age < 0 || e.age >= every {
		e.prices.update(&e.model, int(e.pbMask)+1)
		e.age = 0
	}
	if e.cfg.Fast {
		e.fast(ext)
	} else {
		e.normal(h, ext)
	}
}

// avail is the data at p that the finder sees.
func (e *Encoder) avail(p int) int { return min(len(e.buf)-p, maxLen) }

// skip inserts the n positions from p into the finder.
func (e *Encoder) skip(p, n int) {
	for ; n > 0; n, p = n-1, p+1 {
		e.finder.skip(e.buf, p, e.avail(p))
	}
}

// repLen is the length of the match at p at the zero-based distance d, up to
// limit; hist is the data before p.
func (e *Encoder) repLen(p int, d uint32, hist int64, limit int) int {
	i := p - int(d) - 1
	if int64(d) >= hist || i < 0 || limit < 2 || e.buf[i] != e.buf[p] || e.buf[i+1] != e.buf[p+1] {
		return 0
	}
	return matchLen(e.buf, i, p, 2, limit)
}

// literalContext returns the table of the literal at p and the byte at the last
// distance.
func (e *Encoder) literalContext(p int, hist int64, rep0 uint32) ([]uint16, byte) {
	var prev, match byte
	if hist > 0 {
		prev = e.buf[p-1]
	}
	if i := p - int(rep0) - 1; i >= 0 {
		match = e.buf[i]
	}
	ctx := int((uint32(hist)&e.lpMask)<<e.cfg.LC + uint32(prev)>>(8-e.cfg.LC))
	return e.lit[0x300*ctx:][:0x300], match
}

// after returns the state following a symbol.
func after(state uint32, back int32, length int) uint32 {
	switch {
	case back == literal:
		if state < 4 {
			return 0
		}
		if state < 10 {
			return state - 3
		}
		return state - 6
	case state < 7:
		switch {
		case back >= 4:
			return 7
		case length == 1:
			return 9
		}
		return 8
	case back >= 4:
		return 10
	}
	return 11
}

// rotate applies a symbol to the repeated distances.
func rotate(reps *[4]uint32, back int32) {
	switch {
	case back >= 4:
		reps[3], reps[2], reps[1], reps[0] = reps[2], reps[1], reps[0], uint32(back-4)
	case back == 1:
		reps[1], reps[0] = reps[0], reps[1]
	case back == 2:
		reps[2], reps[1], reps[0] = reps[1], reps[0], reps[2]
	case back == 3:
		reps[3], reps[2], reps[1], reps[0] = reps[2], reps[1], reps[0], reps[3]
	}
}

// code writes the symbol at pos and moves past it. The finder is not touched.
func (e *Encoder) code(back int32, length int) {
	m, r := &e.model, &e.rc
	state := e.state % numStates
	posState := uint32(e.hist) & e.pbMask
	state2 := (state<<4 + posState) % (numStates * posStatesMax)
	if back == literal {
		r.bit(&m.isMatch[state2], 0)
		probs, match := e.literalContext(e.pos, e.hist, e.reps[0])
		r.literalBits(probs, e.buf[e.pos], match, state >= 7)
	} else {
		r.bit(&m.isMatch[state2], 1)
		if back >= 4 {
			r.bit(&m.isRep[state], 0)
			r.length(&m.length, uint32(length-2), posState)
			r.distance(m, uint32(back-4), uint32(min(length-2, 3)))
		} else {
			r.bit(&m.isRep[state], 1)
			if back == 0 {
				r.bit(&m.isRepG0[state], 0)
				r.bit(&m.isRep0Long[state2], uint32(min(length-1, 1)))
			} else {
				r.bit(&m.isRepG0[state], 1)
				r.bit(&m.isRepG1[state], uint32(min(int(back)-1, 1)))
				if back >= 2 {
					r.bit(&m.isRepG2[state], uint32(back-2))
				}
			}
			if length > 1 {
				r.length(&m.repLength, uint32(length-2), posState)
			}
		}
	}
	rotate(&e.reps, back)
	e.state = after(state, back, length)
	e.pos += length
	e.hist += int64(length)
	e.age++
}

// repFlags is the price of naming repeated distance i for a match of length 2
// or more.
func (e *Encoder) repFlags(i int, state, state2 uint32) uint32 {
	m := &e.model
	switch i {
	case 0:
		return price0(m.isRepG0[state]) + price1(m.isRep0Long[state2])
	case 1:
		return price1(m.isRepG0[state]) + price0(m.isRepG1[state])
	}
	return price1(m.isRepG0[state]) + price1(m.isRepG1[state]) + price(m.isRepG2[state], uint32(i-2))
}

type choice struct {
	back   int32
	length int // 0 if nothing is cheaper than literals
	price  uint32
	saving int
}

// choose picks the match or repeated match at p that saves the most over
// literals of price lit.
func (e *Encoder) choose(p int, hist int64, state uint32, matches []match, limit int, lit uint32) (best choice) {
	m := &e.model
	posState := uint32(hist) & e.pbMask
	matched := price1(m.isMatch[(state<<4+posState)%(numStates*posStatesMax)])
	for i, d := range e.reps {
		n := e.repLen(p, d, hist, limit)
		if n < 2 {
			continue
		}
		state2 := (state<<4 + posState) % (numStates * posStatesMax)
		cost := matched + price1(m.isRep[state]) + e.repFlags(i, state, state2) + e.prices.repLength[posState&15][n-2]
		if saving := n*int(lit) - int(cost); saving > best.saving {
			best = choice{int32(i), n, cost, saving}
		}
	}
	normal := matched + price0(m.isRep[state])
	for _, c := range matches {
		n := min(c.length, limit)
		if n < 2 {
			continue
		}
		cost := normal + e.prices.length[posState&15][n-2] + e.prices.distance(c.dist-1, n)
		if saving := n*int(lit) - int(cost); saving >= best.saving && saving > 0 {
			best = choice{int32(c.dist-1) + 4, n, cost, saving}
		}
	}
	return best
}

func (e *Encoder) literalCost(p int, hist int64, state, rep0 uint32) uint32 {
	posState := uint32(hist) & e.pbMask
	probs, match := e.literalContext(p, hist, rep0)
	return price0(e.model.isMatch[(state<<4+posState)%(numStates*posStatesMax)]) +
		literalPrice(probs, e.buf[p], match, state >= 7)
}

// single codes one byte: as a repeat of the byte at the last distance if it is
// that one, else as a literal.
func (e *Encoder) single() {
	if i := e.pos - int(e.reps[0]) - 1; int64(e.reps[0]) < e.hist && i >= 0 && e.buf[i] == e.buf[e.pos] {
		e.code(0, 1)
		return
	}
	e.code(literal, 1)
}

// fast codes one symbol, looking at most one position ahead.
func (e *Encoder) fast(ext int) {
	p := e.pos
	if e.ahead {
		e.matches, e.look = e.look, e.matches
		e.ahead = false
	} else {
		e.matches = e.finder.find(e.buf, p, e.avail(p), e.matches[:0])
	}
	limit := min(ext, maxLen)
	state := e.state % numStates
	lit := e.literalCost(p, e.hist, state, e.reps[0])
	first := e.choose(p, e.hist, state, e.matches, limit, lit)
	if first.length == 0 {
		e.single()
		return
	}
	if first.length >= e.cfg.Lazy || first.length >= limit {
		e.code(first.back, first.length)
		e.skip(p+1, first.length-1)
		return
	}
	// Would a literal here and a match at the next position be cheaper?
	e.look = e.finder.find(e.buf, p+1, e.avail(p+1), e.look[:0])
	next := after(state, literal, 1)
	second := e.choose(p+1, e.hist+1, next, e.look, limit-1, lit)
	if second.length > 0 {
		span := max(first.length, 1+second.length)
		now := int(first.price) + (span-first.length)*int(lit)
		later := int(lit) + int(second.price) + (span-1-second.length)*int(lit)
		if later < now {
			e.code(literal, 1)
			e.ahead = true
			return
		}
	}
	e.code(first.back, first.length)
	e.skip(p+2, first.length-2)
}

// normal finds the cheapest way to code the next h bytes, or as far as a long
// match, and codes it.
func (e *Encoder) normal(h, ext int) {
	m := &e.model
	opt := e.opt
	opt[0] = node{state: uint8(e.state % numStates), reps: e.reps}
	end := 0
	relax := func(to int, price uint32, from int, back int32) {
		for end < to {
			end++
			opt[end].price = ^uint32(0)
		}
		if n := &opt[to]; price < n.price {
			n.price, n.from, n.back = price, int32(from), back
		}
	}
	for i := 0; i == 0 || i < end; i++ {
		n := &opt[i]
		if i > 0 {
			prev := &opt[n.from]
			n.reps = prev.reps
			rotate(&n.reps, n.back)
			n.state = uint8(after(uint32(prev.state), n.back, i-int(n.from)))
		}
		p, hist, state := e.pos+i, e.hist+int64(i), uint32(n.state)%numStates
		e.matches = e.finder.find(e.buf, p, e.avail(p), e.matches[:0])
		limit := min(ext-i, maxLen)

		var repLens [4]int
		longest := 0
		for r, d := range n.reps {
			repLens[r] = e.repLen(p, d, hist, limit)
			if repLens[r] > repLens[longest] {
				longest = r
			}
		}
		// A long match is taken as it is, and ends the plan.
		take, back := repLens[longest], int32(longest)
		if take < e.cfg.Nice && len(e.matches) > 0 {
			if last := e.matches[len(e.matches)-1]; min(last.length, limit) >= e.cfg.Nice {
				take, back = min(last.length, limit), int32(last.dist-1)+4
			}
		}
		if take >= e.cfg.Nice {
			end = i + take
			opt[end].from, opt[end].back = int32(i), back
			e.skip(p+1, take-1)
			break
		}

		room := h - i // lengths that stay inside the horizon
		posState := uint32(hist) & e.pbMask
		state2 := (state<<4 + posState) % (numStates * posStatesMax)
		base := n.price
		probs, match := e.literalContext(p, hist, n.reps[0])
		relax(i+1, base+price0(m.isMatch[state2])+literalPrice(probs, e.buf[p], match, state >= 7), i, literal)
		matched := base + price1(m.isMatch[state2])
		repeated := matched + price1(m.isRep[state])
		if d := int(n.reps[0]); int64(d) < hist && p-d-1 >= 0 && e.buf[p-d-1] == e.buf[p] {
			relax(i+1, repeated+price0(m.isRepG0[state])+price0(m.isRep0Long[state2]), i, 0)
		}
		for r, length := range repLens {
			length = min(length, room)
			if length < 2 {
				continue
			}
			c := repeated + e.repFlags(r, state, state2)
			lens := &e.prices.repLength[posState&15]
			for l := 2; l <= length; l++ {
				relax(i+l, c+lens[l-2], i, int32(r))
			}
		}
		normal := matched + price0(m.isRep[state])
		lens := &e.prices.length[posState&15]
		l := 2
		for _, c := range e.matches {
			d := c.dist - 1
			for top := min(c.length, limit, room); l <= top; l++ {
				relax(i+l, normal+lens[l-2]+e.prices.distance(d, l), i, int32(d)+4)
			}
		}
	}

	e.path = e.path[:0]
	for j := end; j > 0; j = int(opt[j].from) {
		e.path = append(e.path, int32(j))
	}
	for k := len(e.path) - 1; k >= 0; k-- {
		j := e.path[k]
		e.code(opt[j].back, int(j-opt[j].from))
	}
}
