package zstdcore

// maxStretch is the longest run of positions the optimal parser prices before
// it decides.
const maxStretch = 4096

// cell is the cheapest known way to reach a position of a stretch.
type cell struct {
	price  uint32
	n      uint32 // the length of the match that arrives here; 0 for a literal
	off    uint32
	litlen uint32 // literals pending here
	rep    Repeats
}

// optimal is what the optimal strategies keep: the symbol counts that prices
// come from, and the cells of the stretch being priced. Prices are in 1/256
// bit.
type optimal struct {
	seen     bool // the counts hold a block's
	litCount [256]uint32
	llCount  [maxLLCode + 1]uint32
	mlCount  [maxMLCode + 1]uint32
	ofCount  [maxOFCode + 1]uint32

	lit [256]uint32
	ll  [maxLLCode + 1]uint32
	ml  [maxMLCode + 1]uint32
	of  [maxOFCode + 1]uint32

	cells   [maxStretch]cell
	path    []Sequence // matches of a stretch, the last first; lit is the end
	scratch Block
}

func (o *optimal) reset() { o.seen = false }

func setPrices(price, count []uint32) {
	var sum uint32
	for _, c := range count {
		sum += max(c, 1)
	}
	total := log2(sum)
	for i, c := range count {
		price[i] = total - log2(max(c, 1))
	}
}

// begin sets the prices for a block.
func (o *optimal) begin(block []byte) {
	if !o.seen {
		var count [256]uint32
		histogram(block, &count)
		for i, c := range count {
			o.litCount[i] = c >> 4
		}
		for i := range o.llCount {
			o.llCount[i] = uint32(max(llDefault[i], 1))
		}
		for i := range o.mlCount {
			o.mlCount[i] = uint32(max(mlDefault[i], 1))
		}
		clear(o.ofCount[:])
		for i, p := range ofDefault {
			o.ofCount[i] = uint32(max(p, 1))
		}
	}
	setPrices(o.lit[:], o.litCount[:])
	setPrices(o.ll[:], o.llCount[:])
	setPrices(o.ml[:], o.mlCount[:])
	setPrices(o.of[:], o.ofCount[:])
}

// learn halves the counts and adds those of a parsed block: its sequences,
// their literals and the literals after the last.
func (o *optimal) learn(seqs []Sequence, lits, rest []byte, rep Repeats) {
	for _, t := range [][]uint32{o.litCount[:], o.llCount[:], o.mlCount[:], o.ofCount[:]} {
		for i := range t {
			t[i] /= 2
		}
	}
	for _, b := range [2][]byte{lits, rest} {
		for _, c := range b {
			o.litCount[c]++
		}
	}
	for _, q := range seqs {
		o.llCount[llCode(q.Literals)]++
		o.mlCount[mlCode(q.Length-3)]++
		o.ofCount[highBit(rep.Code(q.Distance, q.Literals))]++
	}
	o.seen = true
}

func (o *optimal) litLengthPrice(n uint32) uint32 {
	// The parser prices a literal before knowing that a match follows, so n may
	// be a whole block, one more than the last code holds (RFC 8878
	// 3.1.1.3.2.1.1).
	c := min(llCode(n), maxLLCode)
	return o.ll[c] + uint32(llExtra[c])<<8
}

func (o *optimal) matchPrice(n uint32) uint32 {
	c := mlCode(n - 3)
	price := o.ml[c] + uint32(mlExtra[c])<<8
	if n == 3 {
		price += 2 << 8
	}
	return price
}

// offsetPrice prices off after lit literals with rep in force.
func (o *optimal) offsetPrice(off, lit uint32, rep Repeats) uint32 {
	c := highBit(rep.Code(off, lit))
	return o.of[c] + uint32(c)<<8
}

// candidates returns the matches at ip worth pricing, each longer than the one
// before: those at a repeat offset, then those of the tree.
func (m *MatchFinder) candidates(win []byte, ip int, rep Repeats, noLiterals bool) []candidate {
	m.found = m.found[:0]
	shortest := int(min(m.p.MinMatch, 4))
	best := max(shortest, 3) - 1
	offs := [3]uint32{rep[0], rep[1], rep[2]}
	if noLiterals {
		offs = [3]uint32{rep[1], rep[2], rep[0] - 1}
	}
	for _, off := range offs {
		d := int(off)
		if d == 0 || d > ip || d > m.maxDist || ip+best >= len(win) {
			continue
		}
		if n := matchLen(win, ip-d, ip, len(win)); n > best {
			best = n
			m.found = append(m.found, candidate{n, d})
		}
	}
	if best >= m.p.TargetLength || ip+best >= len(win) {
		// Good enough to take; the tree will catch up later.
		return m.found
	}
	m.search(win, ip, best)
	if k := len(m.found); k > 0 && m.found[k-1].n == treeDepth {
		c := &m.found[k-1]
		c.n += matchLen(win, ip+c.n-c.off, ip+c.n, len(win))
	}
	return m.found
}

// parse is the parse of the optimal strategies. It returns where the literals
// after the last match begin.
func (m *MatchFinder) parse(win []byte, start int, rep Repeats, s *Block) int {
	if m.opt == nil {
		m.opt = new(optimal)
	}
	o := m.opt
	o.begin(win[start:])
	// btultra2 parses the first block of a frame a first time to learn its
	// statistics, where there is no history to lose by starting over.
	if m.p.Strategy == Ultra2 && !o.seen && start == 0 && m.next == 0 {
		o.scratch.Reset()
		anchor := m.parseStretches(win, start, rep, &o.scratch)
		o.learn(o.scratch.seqs, o.scratch.lits, win[anchor:], rep)
		clear(m.hash)
		m.next = 0
		o.begin(win[start:])
	}
	from, lits := len(s.seqs), len(s.lits)
	anchor := m.parseStretches(win, start, rep, s)
	o.learn(s.seqs[from:], s.lits[lits:], win[anchor:], rep)
	return anchor
}

func (m *MatchFinder) parseStretches(win []byte, start int, rep Repeats, s *Block) int {
	o := m.opt
	end := len(win)
	nice := min(max(m.p.TargetLength, 4), maxStretch-1)
	anchor := start
	emit := func(at, off, n int) {
		s.add(win[anchor:at], off, n)
		rep.Code(uint32(off), uint32(at-anchor))
		anchor = at + n
	}
	for ip := start; ip < end-8; {
		lit := uint32(ip - anchor)
		found := m.candidates(win, ip, rep, lit == 0)
		if len(found) == 0 {
			ip++
			continue
		}
		if c := found[len(found)-1]; c.n >= nice {
			emit(ip, c.off, c.n)
			ip = anchor
			continue
		}
		o.cells[0] = cell{price: o.litLengthPrice(lit), litlen: lit, rep: rep}
		last := o.relax(0, 0, found)
		var tail candidate
		for cur := 1; cur <= last; cur++ {
			prev, c := &o.cells[cur-1], &o.cells[cur]
			ll := prev.litlen
			price := prev.price + o.lit[win[ip+cur-1]] + o.litLengthPrice(ll+1) - o.litLengthPrice(ll)
			if price <= c.price {
				*c = cell{price: price, litlen: ll + 1, rep: prev.rep}
			} else {
				from := &o.cells[cur-int(c.n)]
				c.rep = from.rep
				c.rep.Code(c.off, from.litlen)
			}
			if cur == last || ip+cur >= end-8 {
				continue
			}
			found := m.candidates(win, ip+cur, c.rep, c.litlen == 0)
			if len(found) == 0 {
				continue
			}
			if long := found[len(found)-1]; long.n >= nice || cur+long.n >= maxStretch {
				tail, last = long, cur
				break
			}
			last = o.relax(cur, last, found)
		}

		// The cheapest path ends at last; follow it back.
		o.path = o.path[:0]
		for cur := last; cur > 0; {
			if c := &o.cells[cur]; c.n != 0 {
				o.path = append(o.path, Sequence{uint32(cur), c.n, c.off})
				cur -= int(c.n)
			} else {
				cur--
			}
		}
		for i := len(o.path) - 1; i >= 0; i-- {
			q := o.path[i]
			emit(ip+int(q.Literals)-int(q.Length), int(q.Distance), int(q.Length))
		}
		if tail.n > 0 {
			emit(ip+last, tail.off, tail.n)
		}
		ip = max(ip+last, anchor)
	}
	return anchor
}

// relax offers every length of the candidates found at cell cur to the cells
// they reach, and returns the farthest cell reached.
func (o *optimal) relax(cur, last int, found []candidate) int {
	from := &o.cells[cur]
	base := from.price + o.litLengthPrice(0)
	shortest := found[0].n
	if shortest > 4 {
		shortest = 4
	}
	for _, c := range found {
		if cur+c.n >= maxStretch {
			break
		}
		offPrice := base + o.offsetPrice(uint32(c.off), from.litlen, from.rep)
		for n := shortest; n <= c.n; n++ {
			at := cur + n
			for last < at {
				last++
				o.cells[last] = cell{price: 1 << 31}
			}
			if price := offPrice + o.matchPrice(uint32(n)); price < o.cells[at].price {
				o.cells[at] = cell{price: price, n: uint32(n), off: uint32(c.off)}
			}
		}
		shortest = c.n + 1
	}
	return last
}
