// The variant I model, from Model.cpp of Dmitry Shkarin's PPMd var.I rev. 1
// (public domain). The freeze restore method is left out: no zip writer uses
// it.

package ppmd

// The flags of a context.
const (
	flagRescaled = 0x04 // its frequencies have been halved
	flagHigh     = 0x08 // it holds a symbol of 0x40 or more
	flagAfter    = 0x10 // the symbol that leads to it is 0x40 or more
)

// orderBound is the depth above which the cut-off restore drops contexts that
// lead nowhere.
const orderBound = 9

type modelI struct {
	allocI

	maxC  uint32 // the longest context
	found uint32 // the state of the symbol just coded; 0 after an escape

	orderFall, maxOrder int
	method              RestoreMethod
	initEsc             uint32
	prevSuccess         uint32
	runLength, initRL   int32
	numMasked           int // symbols excluded, less one

	// A symbol is excluded if its mask holds the number of the current epoch,
	// which changes with every symbol coded.
	mask  [256]uint32
	epoch uint32

	see      [24][32]see
	dummySee see
	binSumm  [25][64]uint16
}

// freqClass groups frequencies and symbol counts, five apart and then in ever
// longer runs.
var freqClass = func() (t [260]uint8) {
	for i := range 5 {
		t[i] = uint8(i)
	}
	for i, m, k, step := 5, 5, 1, 1; i < 260; i++ {
		t[i] = uint8(m)
		if k--; k == 0 {
			step++
			k = step
			m++
		}
	}
	return t
}()

// num is the number of symbols of a context, less one.
func (p *modelI) num(c uint32) int           { return int(p.m[c]) }
func (p *modelI) summ(c uint32) uint32       { return uint32(p.m.u16(c + 2)) }
func (p *modelI) setSumm(c uint32, v uint32) { p.m.put16(c+2, uint16(v)) }
func (p *modelI) stats(c uint32) uint32      { return p.m.u32(c + 4) }
func (p *modelI) setStats(c, v uint32)       { p.m.put32(c+4, v) }
func (p *modelI) suffix(c uint32) uint32     { return p.m.u32(c + 8) }

func highFlag(sym byte) byte {
	if sym >= 0x40 {
		return flagHigh
	}
	return 0
}

// init starts a model for a new stream.
func (p *modelI) init(order int, method RestoreMethod) {
	p.maxOrder, p.method = order, method
	p.initEsc, p.found = 0, 0
	p.mask, p.epoch = [256]uint32{}, 0
	p.restart()
}

func (p *modelI) restart() {
	m := p.m
	p.reset()
	p.orderFall = p.maxOrder
	p.initRL = -int32(min(p.maxOrder, 12)) - 1
	p.runLength = p.initRL
	p.prevSuccess = 0

	root := p.allocContext()
	s := p.alloc(128)
	p.maxC = root
	m[root], m[root+1] = 255, 0
	p.setSumm(root, 257)
	p.setStats(root, s)
	m.put32(root+8, 0)
	for i := range 256 {
		m[s], m[s+1] = byte(i), 1
		m.setSucc(s, 0)
		s += stateSize
	}

	i := 0
	for c := range p.binSumm {
		for int(freqClass[i]) == c {
			i++
		}
		for k, esc := range initBinEsc {
			v := uint16(binScale - uint32(esc)/uint32(i+1))
			for j := k; j < 64; j += 8 {
				p.binSumm[c][j] = v
			}
		}
	}
	i = 0
	for c := range p.see {
		for int(freqClass[i+3]) == c+3 {
			i++
		}
		for k := range p.see[c] {
			p.see[c][k] = see{sum: uint16((2*i + 5) << (periodBits - 4)), shift: periodBits - 4, count: 7}
		}
	}
	// The estimator for a full context never adapts.
	p.dummySee = see{sum: 0xAF8F, shift: 0xAC, count: 0x84}
}

// refresh shrinks the states of c, which fill oldNU units, to fit, and halves
// their frequencies if scale is 1.
func (p *modelI) refresh(c uint32, oldNU int, scale uint32) {
	m := p.m
	i := p.num(c)
	s := p.shrink(p.stats(c), oldNU, (i+2)>>1)
	p.setStats(c, s)
	flags := m[c+1]&(flagAfter+flagRescaled*byte(scale)) + highFlag(m[s])
	esc := int32(p.summ(c)) - int32(m[s+1])
	m[s+1] = byte((uint32(m[s+1]) + scale) >> scale)
	sum := uint32(m[s+1])
	for ; i > 0; i-- {
		s += stateSize
		esc -= int32(m[s+1])
		m[s+1] = byte((uint32(m[s+1]) + scale) >> scale)
		sum += uint32(m[s+1])
		flags |= highFlag(m[s])
	}
	m[c+1] = flags
	p.setSumm(c, sum+uint32((esc+int32(scale))>>scale))
}

// cutOff prunes the context c of the given depth and those below it: successors
// that still point into the text are dropped, with what is left empty. It
// returns c, or 0 if c is gone. It recurses at most maxOrder deep.
func (p *modelI) cutOff(c uint32, order int) uint32 {
	m := p.m
	if p.num(c) == 0 {
		s := c + 2
		if succ := m.succ(s); succ >= p.unitsStart {
			if order < p.maxOrder {
				succ = p.cutOff(succ, order+1)
			} else {
				succ = 0
			}
			m.setSucc(s, succ)
			if succ != 0 || order <= orderBound {
				return c
			}
		}
		p.releaseContext(c)
		return 0
	}
	units := (p.num(c) + 2) >> 1
	stats := p.moveUp(p.stats(c), units)
	p.setStats(c, stats)
	i := p.num(c)
	for k := i; k >= 0; k-- {
		s := stats + uint32(k)*stateSize
		switch succ := m.succ(s); {
		case succ < p.unitsStart:
			m.setSucc(s, 0)
			m.swap(s, stats+uint32(i)*stateSize)
			i--
		case order < p.maxOrder:
			m.setSucc(s, p.cutOff(succ, order+1))
		default:
			m.setSucc(s, 0)
		}
	}
	if i != p.num(c) && order != 0 {
		m[c] = byte(i)
		switch {
		case i < 0:
			p.release(stats, units)
			p.releaseContext(c)
			return 0
		case i == 0:
			m[c+1] = m[c+1]&flagAfter + highFlag(m[stats])
			m.move(c+2, stats, stateSize)
			p.release(stats, units)
			m[c+3] = byte((uint32(m[c+3]) + 11) >> 3)
		default:
			var scale uint32
			if p.summ(c) > 16*uint32(i) {
				scale = 1
			}
			p.refresh(c, units, scale)
		}
	}
	return c
}

// restore recovers from exhausted memory. failed is the context of the chain
// from maxC at which adding the new symbol stopped, and minC the context the
// symbol was found in.
func (p *modelI) restore(failed, minC uint32) {
	m := p.m
	p.text = uint32(len(m)) - p.size
	// Take the new symbol out of the contexts that had already been given it.
	c := p.maxC
	for ; c != failed; c = p.suffix(c) {
		m[c]--
		if m[c] == 0 {
			s := p.stats(c)
			m[c+1] = m[c+1]&flagAfter + highFlag(m[s])
			m.move(c+2, s, stateSize)
			p.releaseContext(s)
			m[c+3] = byte((uint32(m[c+3]) + 11) >> 3)
		} else {
			p.refresh(c, (p.num(c)+3)>>1, 0)
		}
	}
	for ; c != minC; c = p.suffix(c) {
		if p.num(c) == 0 {
			m[c+3] -= m[c+3] >> 1
			continue
		}
		p.setSumm(c, p.summ(c)+4)
		if p.summ(c) > 128+4*uint32(p.num(c)) {
			p.refresh(c, (p.num(c)+2)>>1, 1)
		}
	}
	if p.method == Restart || p.used() < p.size>>1 {
		p.restart()
		return
	}
	// Cut off.
	for p.suffix(p.maxC) != 0 {
		p.maxC = p.suffix(p.maxC)
	}
	for {
		p.cutOff(p.maxC, 0)
		p.expandText()
		if p.used() <= 3*(p.size>>2) {
			break
		}
	}
	p.glueCount = 0
	p.orderFall = p.maxOrder
}

func (p *modelI) find(s uint32, sym byte) uint32 {
	for p.m[s] != sym {
		s += stateSize
	}
	return s
}

// reduceOrder is for a symbol found in minC with no successor: it looks down
// the suffixes for one, pointing those without at the current end of the text.
// found1, if not 0, is the symbol's state in the suffix of minC, already
// raised. It returns 0 when memory is exhausted.
func (p *modelI) reduceOrder(found1, minC uint32) uint32 {
	m := p.m
	c, upBranch := minC, p.text
	sym := m[p.found]
	var states [MaxOrderI + 1]uint32
	n := 1
	states[0] = p.found
	m.setSucc(p.found, upBranch)
	p.orderFall++
	s := found1
	if s != 0 {
		c = p.suffix(c)
	}
	for ; ; s = 0 {
		if s == 0 {
			if p.suffix(c) == 0 {
				return c
			}
			c = p.suffix(c)
			if p.num(c) != 0 {
				s = p.find(p.stats(c), sym)
				if m[s+1] < maxFreq-9 {
					m[s+1] += 2
					p.setSumm(c, p.summ(c)+2)
				}
			} else {
				s = c + 2
				if m[s+1] < 32 {
					m[s+1]++
				}
			}
		}
		if m.succ(s) != 0 {
			break
		}
		states[n] = s
		n++
		m.setSucc(s, upBranch)
		p.orderFall++
	}
	if m.succ(s) <= upBranch {
		found := p.found
		p.found = s
		m.setSucc(s, p.createSuccessors(false, 0, c))
		p.found = found
	}
	if p.orderFall == 1 && minC == p.maxC {
		m.setSucc(p.found, m.succ(s))
		p.text--
	}
	return m.succ(s)
}

// createSuccessors turns successors that still point into the text into
// contexts, from c down, and returns the longest. With skip the found state is
// left alone. found1, if not 0, is the symbol's state in the suffix of c. It
// returns 0 when memory is exhausted.
func (p *modelI) createSuccessors(skip bool, found1, c uint32) uint32 {
	m := p.m
	upBranch := m.succ(p.found)
	sym := m[p.found]
	var states [MaxOrderI + 1]uint32
	n := 0
	walk := true
	if !skip {
		states[0] = p.found
		n = 1
		walk = p.suffix(c) != 0
	}
	if walk {
		s := found1
		if s != 0 {
			c = p.suffix(c)
		}
		for {
			if s == 0 {
				c = p.suffix(c)
				if p.num(c) != 0 {
					s = p.find(p.stats(c), sym)
					if m[s+1] < maxFreq-9 {
						m[s+1]++
						p.setSumm(c, p.summ(c)+1)
					}
				} else {
					s = c + 2
					if p.num(p.suffix(c)) == 0 && m[s+1] < 24 {
						m[s+1]++
					}
				}
			}
			if succ := m.succ(s); succ != upBranch {
				c = succ
				break
			}
			states[n] = s
			n++
			s = 0
			if p.suffix(c) == 0 {
				break
			}
		}
	}
	if n == 0 {
		return c
	}

	// The new contexts hold one symbol each: the one that followed in the text.
	flags := byte(0)
	if sym >= 0x40 {
		flags = flagAfter
	}
	newSym := m[upBranch]
	flags |= highFlag(newSym)
	var newFreq byte
	if p.num(c) != 0 {
		cf := uint32(m[p.find(p.stats(c), newSym)+1]) - 1
		s0 := p.summ(c) - uint32(p.num(c)) - cf
		if 2*cf <= s0 {
			newFreq = 1
			if 5*cf > s0 {
				newFreq = 2
			}
		} else {
			newFreq = byte(1 + (cf+2*s0-3)/max(s0, 1))
		}
	} else {
		newFreq = m[c+3]
	}
	for ; n != 0; n-- {
		c1 := p.allocContext()
		if c1 == 0 {
			return 0
		}
		m[c1], m[c1+1], m[c1+2], m[c1+3] = 0, flags, newSym, newFreq
		m.put32(c1+4, upBranch+1)
		m.put32(c1+8, c)
		m.setSucc(states[n-1], c1)
		c = c1
	}
	return c
}

// update adds the symbol just coded, found in minC, to the model and moves to
// the context of the next one.
func (p *modelI) update(minC uint32) {
	m := p.m
	fsym := m[p.found]
	ffreq := uint32(m[p.found+1])
	fsucc := m.succ(p.found)
	failed := p.maxC
	var s uint32 // the symbol's state in the suffix of minC

	if c := p.suffix(minC); ffreq < maxFreq/4 && c != 0 {
		if p.num(c) != 0 {
			s = p.stats(c)
			if m[s] != fsym {
				s = p.find(s+stateSize, fsym)
				if m[s+1] >= m[s+1-stateSize] {
					m.swap(s, s-stateSize)
					s -= stateSize
				}
			}
			if m[s+1] < maxFreq-9 {
				m[s+1] += 2
				p.setSumm(c, p.summ(c)+2)
			}
		} else {
			s = c + 2
			if m[s+1] < 32 {
				m[s+1]++
			}
		}
	}

	if p.orderFall == 0 && fsucc != 0 {
		c := p.createSuccessors(true, s, minC)
		m.setSucc(p.found, c)
		if c == 0 {
			p.restore(failed, minC)
			return
		}
		p.maxC = c
		return
	}

	m[p.text] = fsym
	p.text++
	p.textHi = max(p.textHi, p.text)
	succ := p.text
	if p.text >= p.unitsStart {
		p.restore(failed, minC)
		return
	}
	if fsucc == 0 {
		fsucc = p.reduceOrder(s, minC)
	} else if fsucc < p.unitsStart {
		fsucc = p.createSuccessors(false, s, minC)
	}
	if fsucc == 0 {
		p.restore(failed, minC)
		return
	}
	if p.orderFall--; p.orderFall == 0 {
		succ = fsucc
		if p.maxC != minC {
			p.text--
		}
	}

	// Add the symbol to every context that did not have it.
	ns := uint32(p.num(minC))
	s0 := p.summ(minC) - ns - ffreq
	flag := highFlag(fsym)
	for c := failed; c != minC; c = p.suffix(c) {
		ns1 := uint32(p.num(c))
		if ns1 != 0 {
			if ns1&1 != 0 { // the states fill their units
				r := p.expand(p.stats(c), int(ns1+1)>>1)
				if r == 0 {
					p.restore(c, minC)
					return
				}
				p.setStats(c, r)
			}
			if 3*ns1+1 < ns {
				p.setSumm(c, p.summ(c)+1)
			}
		} else {
			r := p.alloc(1)
			if r == 0 {
				p.restore(c, minC)
				return
			}
			m.move(r, c+2, stateSize)
			p.setStats(c, r)
			if m[r+1] < maxFreq/4-1 {
				m[r+1] += m[r+1]
			} else {
				m[r+1] = maxFreq - 4
			}
			sum := uint32(m[r+1]) + p.initEsc
			if ns > 2 {
				sum++
			}
			p.setSumm(c, sum)
		}
		cf := 2 * ffreq * (p.summ(c) + 6)
		sf := s0 + p.summ(c)
		if cf < 6*sf {
			v := uint32(1)
			if cf > sf {
				v++
			}
			if cf >= 4*sf {
				v++
			}
			cf = v
			p.setSumm(c, p.summ(c)+4)
		} else {
			v := uint32(4)
			if cf > 9*sf {
				v++
			}
			if cf > 12*sf {
				v++
			}
			if cf > 15*sf {
				v++
			}
			cf = v
			p.setSumm(c, p.summ(c)+cf)
		}
		m[c]++
		r := p.stats(c) + uint32(m[c])*stateSize
		m.setSucc(r, succ)
		m[r], m[r+1] = fsym, byte(cf)
		m[c+1] |= flag
	}
	p.maxC = fsucc
}

// rescale halves the frequencies of c when one gets large, keeping the list
// sorted.
func (p *modelI) rescale(c uint32) {
	m := p.m
	stats := p.stats(c)
	i := p.num(c)
	s := p.found
	for ; s != stats; s -= stateSize {
		m.swap(s, s-stateSize)
	}
	m[s+1] += 4
	p.setSumm(c, p.summ(c)+4)
	esc := int32(p.summ(c)) - int32(m[s+1])
	// Below the maximum order no symbol may disappear.
	var adder uint32
	if p.orderFall != 0 {
		adder = 1
	}
	m[s+1] = byte((uint32(m[s+1]) + adder) >> 1)
	sum := uint32(m[s+1])
	for ; i > 0; i-- {
		s += stateSize
		esc -= int32(m[s+1])
		m[s+1] = byte((uint32(m[s+1]) + adder) >> 1)
		sum += uint32(m[s+1])
		if m[s+1] > m[s+1-stateSize] {
			tmp := *(*[stateSize]byte)(m[s:])
			r := s
			for {
				m.move(r, r-stateSize, stateSize)
				r -= stateSize
				if r == stats || tmp[1] <= m[r+1-stateSize] {
					break
				}
			}
			*(*[stateSize]byte)(m[r:]) = tmp
		}
	}

	if m[s+1] == 0 { // remove the symbols whose frequency became zero
		for ; m[s+1] == 0; s -= stateSize {
			i++
		}
		esc += int32(i)
		oldNU := (p.num(c) + 2) >> 1
		m[c] -= byte(i)
		if m[c] == 0 {
			tmp := *(*[stateSize]byte)(m[stats:])
			freq := min((2*int32(tmp[1])+esc-1)/max(esc, 1), maxFreq/3)
			tmp[1] = byte(freq)
			p.release(stats, oldNU)
			*(*[stateSize]byte)(m[c+2:]) = tmp
			m[c+1] = m[c+1]&flagAfter + highFlag(tmp[0])
			p.found = c + 2
			return
		}
		stats = p.shrink(stats, oldNU, (p.num(c)+2)>>1)
		p.setStats(c, stats)
		m[c+1] &^= flagHigh
		for k := range p.num(c) + 1 {
			m[c+1] |= highFlag(m[stats+uint32(k)*stateSize])
		}
	}
	p.setSumm(c, sum+uint32(esc-(esc>>1)))
	m[c+1] |= flagRescaled
	p.found = stats
}

// escape returns the estimator of the escape frequency of c, some of whose
// symbols are excluded, and that frequency.
func (p *modelI) escape(c uint32) (*see, uint32) {
	num := p.num(c)
	if num == 255 {
		return &p.dummySee, 1
	}
	i := int(p.m[c+1])
	if p.summ(c) > 11*uint32(num+1) {
		i++
	}
	if 2*num < p.num(p.suffix(c))+p.numMasked {
		i += 2
	}
	s := &p.see[freqClass[num+2]-3][i&31]
	return s, s.mean()
}

// update1 follows a symbol of the list of c found without escape, but not
// first.
func (p *modelI) update1(c, s uint32) {
	m := p.m
	p.found = s
	m[s+1] += 4
	p.setSumm(c, p.summ(c)+4)
	if m[s+1] > m[s+1-stateSize] {
		m.swap(s, s-stateSize)
		p.found = s - stateSize
		if m[p.found+1] > maxFreq {
			p.rescale(c)
		}
	}
}

// update10 follows the first, most probable symbol of the list of c.
func (p *modelI) update10(c uint32) {
	m, s := p.m, p.stats(c)
	sum := p.summ(c)
	p.prevSuccess = 0
	if 2*uint32(m[s+1]) >= sum {
		p.prevSuccess = 1
	}
	p.found = s
	m[s+1] += 4
	p.setSumm(c, sum+4)
	p.runLength += int32(p.prevSuccess)
	if m[s+1] > maxFreq {
		p.rescale(c)
	}
}

// update2 follows a symbol found after an escape.
func (p *modelI) update2(c, s uint32) {
	m := p.m
	p.found = s
	m[s+1] += 4
	p.setSumm(c, p.summ(c)+4)
	if m[s+1] > maxFreq {
		p.rescale(c)
	}
	p.runLength = p.initRL
}

// binProb is the probability of the single symbol of c.
func (p *modelI) binProb(c uint32) *uint16 {
	i := uint32(binIndex[p.num(p.suffix(c))]) + p.prevSuccess + uint32(p.m[c+1]) + uint32(p.runLength>>26)&0x20
	return &p.binSumm[freqClass[p.m[c+3]-1]][i&63]
}

// binSuccess follows the single symbol of c.
func (p *modelI) binSuccess(c uint32) {
	p.found = c + 2
	if p.m[c+3] < 196 {
		p.m[c+3]++
	}
	p.prevSuccess = 1
	p.runLength++
}

// binEscape excludes the single symbol of c, whose probability is now prob.
func (p *modelI) binEscape(c uint32, prob uint16) {
	p.initEsc = uint32(escapeOf[prob>>10&15])
	p.mask[p.m[c+2]] = p.epoch
	p.numMasked, p.prevSuccess, p.found = 0, 0, 0
}

// newSymbol starts the exclusions of the next symbol.
func (p *modelI) newSymbol() {
	p.epoch++
	if p.epoch == 0 {
		p.mask = [256]uint32{}
		p.epoch = 1
	}
}

// escapeAll excludes every symbol of c.
func (p *modelI) escapeAll(c uint32) {
	s := p.stats(c)
	for range p.num(c) + 1 {
		p.mask[p.m[s]] = p.epoch
		s += stateSize
	}
	p.numMasked, p.found = p.num(c), 0
}

// next moves on from the symbol just coded in minC.
func (p *modelI) next(minC uint32) {
	if c := p.m.succ(p.found); p.orderFall == 0 && c >= p.unitsStart {
		p.maxC = c
	} else {
		p.update(minC)
	}
}
