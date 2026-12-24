// The variant H model, from Dmitry Shkarin's PPMd var.H (2001) as Igor Pavlov
// gives it in Ppmd.h, Ppmd7.h and Ppmd7.c of the LZMA SDK. All public domain.

package ppmd

type modelH struct {
	m    block
	size uint32 // Params.Memory
	region

	text, unitsStart, loUnit, hiUnit uint32
	glueCount                        uint32
	free                             [numClasses]uint32

	minC, maxC uint32 // the context being coded in and the longest one
	found      uint32 // the state of the symbol just coded

	orderFall, maxOrder int
	initEsc             uint32
	prevSuccess         uint32
	hiBitsFlag          uint32
	runLength, initRL   int32

	see      [25][16]see
	dummySee see
	binSumm  [128][64]uint16
	// mask holds 0xFF for a symbol that may still be coded and 0 for one that
	// a longer context has already excluded.
	mask [256]uint8
}

// seeRow groups numbers of unexcluded symbols, given less one.
var seeRow = func() (t [256]uint8) {
	for i := range 3 {
		t[i] = uint8(i)
	}
	for i, m, k := 3, 3, 1; i < 256; i++ {
		t[i] = uint8(m)
		if k--; k == 0 {
			m++
			k = m - 2
		}
	}
	return t
}()

func (p *modelH) num(c uint32) int           { return int(p.m.u16(c)) }
func (p *modelH) setNum(c uint32, n int)     { p.m.put16(c, uint16(n)) }
func (p *modelH) summ(c uint32) uint32       { return uint32(p.m.u16(c + 2)) }
func (p *modelH) setSumm(c uint32, v uint32) { p.m.put16(c+2, uint16(v)) }
func (p *modelH) stats(c uint32) uint32      { return p.m.u32(c + 4) }
func (p *modelH) setStats(c, v uint32)       { p.m.put32(c+4, v) }
func (p *modelH) suffix(c uint32) uint32     { return p.m.u32(c + 8) }

// attach gives the model cleared memory for size bytes.
func (p *modelH) attach(size uint32) {
	p.detach()
	p.m, p.size = p.acquire(size), size
	p.loUnit, p.hiUnit = 0, uint32(len(p.m))
}

// detach gives the model's memory back. The model cannot be used until attach.
func (p *modelH) detach() {
	p.giveBack(p.m, p.loUnit, p.hiUnit)
	p.m = nil
}

// init starts a model for a new stream.
func (p *modelH) init(order int) {
	p.maxOrder = order
	p.initEsc, p.hiBitsFlag = 0, 0
	p.restart()
}

func (p *modelH) restart() {
	m := p.m
	p.note(p.loUnit, p.hiUnit)
	p.free = [numClasses]uint32{}
	p.text = uint32(len(m)) - p.size
	p.hiUnit = uint32(len(m))
	p.unitsStart = p.hiUnit - p.size/8/unitSize*7*unitSize
	p.loUnit = p.unitsStart
	p.unitsLo = min(p.unitsLo, p.unitsStart)
	p.glueCount = 0

	p.orderFall = p.maxOrder
	p.initRL = -int32(min(p.maxOrder, 12)) - 1
	p.runLength = p.initRL
	p.prevSuccess = 0

	// The order-0 context takes the last unit, its 256 states the first 128.
	p.hiUnit -= unitSize
	root, s := p.hiUnit, p.loUnit
	p.loUnit += 128 * unitSize
	p.minC, p.maxC, p.found = root, root, s
	p.setNum(root, 256)
	p.setSumm(root, 257)
	p.setStats(root, s)
	m.put32(root+8, 0)
	for i := range 256 {
		m[s], m[s+1] = byte(i), 1
		m.setSucc(s, 0)
		s += stateSize
	}

	for i := range p.binSumm {
		for k, esc := range initBinEsc {
			v := uint16(binScale - uint32(esc)/uint32(i+2))
			for j := k; j < 64; j += 8 {
				p.binSumm[i][j] = v
			}
		}
	}
	for i := range p.see {
		for k := range p.see[i] {
			p.see[i][k] = see{sum: uint16((5*i + 10) << (periodBits - 4)), shift: periodBits - 4, count: 4}
		}
	}
	p.dummySee = see{shift: periodBits, count: 64}
}

// The allocator. A free block starts with the reference to the next one of its
// class; while blocks are being joined it holds a zero stamp (no context or
// state starts with 16 zero bits), its size in units, and the next block.

func (p *modelH) insert(r uint32, class int) {
	p.m.put32(r, p.free[class])
	p.free[class] = r
}

func (p *modelH) remove(class int) uint32 {
	r := p.free[class]
	p.free[class] = p.m.u32(r)
	return r
}

// split frees what is left of a block of class old cut down to class new.
func (p *modelH) split(r uint32, old, new int) {
	nu := int(unitsOf[old]) - int(unitsOf[new])
	r += unitBytes(new)
	i := int(classOf[nu-1])
	if int(unitsOf[i]) != nu {
		i--
		k := int(unitsOf[i])
		p.insert(r+uint32(k)*unitSize, nu-k-1)
	}
	p.insert(r, i)
}

// glue joins adjacent free blocks.
func (p *modelH) glue() {
	m := p.m
	p.glueCount = 255
	if p.loUnit != p.hiUnit {
		m.put16(p.loUnit, 1) // a guard: not free
	}
	var head uint32
	for i := range numClasses {
		nu := uint16(unitsOf[i])
		for next := p.free[i]; next != 0; {
			r := next
			next = m.u32(r)
			m.put16(r, 0)
			m.put16(r+2, nu)
			m.put32(r+4, head)
			head = r
		}
		p.free[i] = 0
	}

	var prev uint32
	for r := head; r != 0; {
		nu := uint32(m.u16(r + 2))
		next := m.u32(r + 4)
		if nu == 0 { // taken by another block: unlink
			if prev == 0 {
				head = next
			} else {
				m.put32(prev+4, next)
			}
			r = next
			continue
		}
		for {
			r2 := r + nu*unitSize
			n2 := uint32(m.u16(r2 + 2))
			if m.u16(r2) != 0 || n2 == 0 || nu+n2 >= 0x10000 {
				break
			}
			nu += n2
			m.put16(r+2, uint16(nu))
			m.put16(r2+2, 0)
		}
		prev, r = r, next
	}

	for r := head; r != 0; {
		nu := int(m.u16(r + 2))
		b := r
		r = m.u32(r + 4)
		if nu == 0 {
			continue
		}
		for ; nu > 128; nu, b = nu-128, b+128*unitSize {
			p.insert(b, numClasses-1)
		}
		i := int(classOf[nu-1])
		if int(unitsOf[i]) != nu {
			i--
			k := int(unitsOf[i])
			p.insert(b+uint32(k)*unitSize, nu-k-1)
		}
		p.insert(b, i)
	}
}

// allocRare serves a request when neither the class list nor the free middle
// can. It returns 0 when memory is exhausted.
func (p *modelH) allocRare(class int) uint32 {
	if p.glueCount == 0 {
		p.glue()
		if p.free[class] != 0 {
			return p.remove(class)
		}
	}
	i := class
	for {
		i++
		if i == numClasses {
			n := unitBytes(class)
			p.glueCount--
			if p.unitsStart-p.text > n {
				p.unitsStart -= n
				p.unitsLo = min(p.unitsLo, p.unitsStart)
				return p.unitsStart
			}
			return 0
		}
		if p.free[i] != 0 {
			break
		}
	}
	r := p.remove(i)
	p.split(r, i, class)
	return r
}

// alloc returns a block for states.
func (p *modelH) alloc(class int) uint32 {
	if p.free[class] != 0 {
		return p.remove(class)
	}
	if n := unitBytes(class); p.hiUnit-p.loUnit >= n {
		r := p.loUnit
		p.loUnit += n
		return r
	}
	return p.allocRare(class)
}

// allocContext returns a unit for a context, taken from the top.
func (p *modelH) allocContext() uint32 {
	if p.hiUnit != p.loUnit {
		p.hiUnit -= unitSize
		return p.hiUnit
	}
	if p.free[0] != 0 {
		return p.remove(0)
	}
	return p.allocRare(0)
}

// find returns the state of sym in the list at s. The model only looks for
// symbols the list holds.
func (p *modelH) find(s uint32, sym byte) uint32 {
	for p.m[s] != sym {
		s += stateSize
	}
	return s
}

// createSuccessors turns successors that still point into the text into
// contexts, and returns the longest. It returns 0 when memory is exhausted.
func (p *modelH) createSuccessors() uint32 {
	m := p.m
	c := p.minC
	upBranch := m.succ(p.found)
	sym := m[p.found]
	var states [MaxOrderH + 1]uint32
	n := 0
	if p.orderFall != 0 {
		states[0] = p.found
		n = 1
	}
	for p.suffix(c) != 0 {
		c = p.suffix(c)
		s := c + 2
		if p.num(c) != 1 {
			s = p.find(p.stats(c), sym)
		}
		if succ := m.succ(s); succ != upBranch {
			c = succ
			if n == 0 {
				return c
			}
			break
		}
		states[n] = s
		n++
	}

	// The new contexts hold one symbol each: the one that followed in the text.
	newSym := m[upBranch]
	upBranch++
	var newFreq byte
	if p.num(c) == 1 {
		newFreq = m[c+3]
	} else {
		cf := uint32(m[p.find(p.stats(c), newSym)+1]) - 1
		s0 := p.summ(c) - uint32(p.num(c)) - cf
		if 2*cf <= s0 {
			newFreq = 1
			if 5*cf > s0 {
				newFreq = 2
			}
		} else {
			newFreq = byte(1 + (2*cf+s0-1)/max(2*s0, 1) + 1)
		}
	}
	for ; n != 0; n-- {
		c1 := p.allocContext()
		if c1 == 0 {
			return 0
		}
		p.setNum(c1, 1)
		m[c1+2], m[c1+3] = newSym, newFreq
		m.put32(c1+4, upBranch)
		m.put32(c1+8, c)
		m.setSucc(states[n-1], c1)
		c = c1
	}
	return c
}

// update adds the symbol just coded to the model and moves to the context of
// the next one.
func (p *modelH) update() {
	m := p.m
	fsym := m[p.found]
	ffreq := uint32(m[p.found+1])

	if ffreq < maxFreq/4 && p.suffix(p.minC) != 0 {
		// Raise the symbol in the suffix context too.
		c := p.suffix(p.minC)
		if p.num(c) == 1 {
			if m[c+3] < 32 {
				m[c+3]++
			}
		} else {
			s := p.stats(c)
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
		}
	}

	if p.orderFall == 0 {
		c := p.createSuccessors()
		if c == 0 {
			p.restart()
			return
		}
		p.minC, p.maxC = c, c
		m.setSucc(p.found, c)
		return
	}

	m[p.text] = fsym
	p.text++
	p.textHi = max(p.textHi, p.text)
	if p.text >= p.unitsStart {
		p.restart()
		return
	}
	maxSucc := p.text
	minSucc := m.succ(p.found)
	if minSucc != 0 {
		if minSucc <= maxSucc { // still in the text
			if minSucc = p.createSuccessors(); minSucc == 0 {
				p.restart()
				return
			}
		}
		if p.orderFall--; p.orderFall == 0 {
			maxSucc = minSucc
			if p.maxC != p.minC {
				p.text--
			}
		}
	} else {
		// Only the order-0 context has no successor.
		m.setSucc(p.found, maxSucc)
		minSucc = p.minC
	}

	mc, c := p.minC, p.maxC
	p.minC, p.maxC = minSucc, minSucc
	if c == mc {
		return
	}

	// Add the symbol to every context that did not have it.
	ns := uint32(p.num(mc))
	s0 := p.summ(mc) - ns - (uint32(m[p.found+1]) - 1)
	for ; c != mc; c = p.suffix(c) {
		ns1 := uint32(p.num(c))
		var sum uint32
		if ns1 != 1 {
			if ns1&1 == 0 { // the states fill their units
				oldNU := ns1 >> 1
				i := int(classOf[oldNU-1])
				if i != int(classOf[oldNU]) {
					r := p.alloc(i + 1)
					if r == 0 {
						p.restart()
						return
					}
					old := p.stats(c)
					m.move(r, old, oldNU*unitSize)
					p.insert(old, i)
					p.setStats(c, r)
				}
			}
			old := p.summ(c)
			sum = old
			if 2*ns1 < ns {
				sum++
			}
			if 4*ns1 <= ns && old <= 8*ns1 {
				sum += 2
			}
		} else {
			s := p.alloc(0)
			if s == 0 {
				p.restart()
				return
			}
			m.move(s, c+2, stateSize)
			p.setStats(c, s)
			freq := uint32(m[s+1])
			if freq < maxFreq/4-1 {
				freq <<= 1
			} else {
				freq = maxFreq - 4
			}
			m[s+1] = byte(freq)
			sum = freq + p.initEsc
			if ns > 3 {
				sum++
			}
		}

		s := p.stats(c) + ns1*stateSize
		cf := 2 * (sum + 6) * uint32(m[p.found+1])
		sf := s0 + sum
		m[s] = fsym
		p.setNum(c, int(ns1)+1)
		m.setSucc(s, maxSucc)
		if cf < 6*sf {
			v := uint32(1)
			if cf > sf {
				v++
			}
			if cf >= 4*sf {
				v++
			}
			cf = v
			sum += 3
		} else {
			v := uint32(4)
			if cf >= 9*sf {
				v++
			}
			if cf >= 12*sf {
				v++
			}
			if cf >= 15*sf {
				v++
			}
			cf = v
			sum += cf
		}
		p.setSumm(c, sum)
		m[s+1] = byte(cf)
	}
}

// rescale halves the frequencies of the current context when one gets large,
// keeping the list sorted.
func (p *modelH) rescale() {
	m := p.m
	stats := p.stats(p.minC)
	s := p.found

	// Move the coded symbol to the front.
	if s != stats {
		tmp := *(*[stateSize]byte)(m[s:])
		for ; s != stats; s -= stateSize {
			m.move(s, s-stateSize, stateSize)
		}
		*(*[stateSize]byte)(m[s:]) = tmp
	}

	sum := uint32(m[s+1])
	esc := p.summ(p.minC) - sum
	// Below the maximum order no symbol may disappear.
	var adder uint32
	if p.orderFall != 0 {
		adder = 1
	}
	sum = (sum + 4 + adder) >> 1
	m[s+1] = byte(sum)

	for i := p.num(p.minC) - 1; i > 0; i-- {
		s += stateSize
		freq := uint32(m[s+1])
		esc -= freq
		freq = (freq + adder) >> 1
		sum += freq
		m[s+1] = byte(freq)
		if byte(freq) > m[s+1-stateSize] {
			tmp := *(*[stateSize]byte)(m[s:])
			r := s
			for {
				m.move(r, r-stateSize, stateSize)
				r -= stateSize
				if r == stats || byte(freq) <= m[r+1-stateSize] {
					break
				}
			}
			*(*[stateSize]byte)(m[r:]) = tmp
		}
	}

	if m[s+1] == 0 { // remove the symbols whose frequency became zero
		i := 0
		for ; m[s+1] == 0; s -= stateSize {
			i++
		}
		esc += uint32(i)
		mc := p.minC
		num := p.num(mc)
		numNew := num - i
		p.setNum(mc, numNew)
		n0 := (num + 1) >> 1
		if numNew == 1 {
			freq := uint32(m[stats+1])
			for {
				esc >>= 1
				freq = (freq + 1) >> 1
				if esc <= 1 {
					break
				}
			}
			m.move(mc+2, stats, stateSize)
			m[mc+3] = byte(freq)
			p.found = mc + 2
			p.insert(stats, int(classOf[n0-1]))
			return
		}
		n1 := (numNew + 1) >> 1
		if n0 != n1 {
			i0, i1 := int(classOf[n0-1]), int(classOf[n1-1])
			if i0 != i1 {
				if p.free[i1] != 0 {
					r := p.remove(i1)
					p.setStats(mc, r)
					m.move(r, stats, uint32(n1)*unitSize)
					p.insert(stats, i0)
				} else {
					p.split(stats, i0, i1)
				}
			}
		}
	}
	p.setSumm(p.minC, sum+esc-(esc>>1))
	p.found = p.stats(p.minC)
}

// escape returns the estimator of the escape frequency of the current context,
// in which excluded symbols are masked, and that frequency.
func (p *modelH) escape(masked int) (*see, uint32) {
	mc := p.minC
	num := p.num(mc)
	if num == 256 {
		return &p.dummySee, 1
	}
	free := num - masked
	i := int(p.hiBitsFlag)
	if uint32(free) < uint32(p.num(p.suffix(mc))-num) { // wraps, as the format has it
		i++
	}
	if int(p.summ(mc)) < 11*num {
		i += 2
	}
	if masked > free {
		i += 4
	}
	s := &p.see[seeRow[free-1]][i]
	return s, s.mean()
}

func (p *modelH) nextContext() {
	if c := p.m.succ(p.found); p.orderFall == 0 && c > p.text {
		p.minC, p.maxC = c, c
	} else {
		p.update()
	}
}

// update1 follows a symbol found in the list without escape, but not first.
func (p *modelH) update1() {
	m, s := p.m, p.found
	freq := int(m[s+1]) + 4
	p.setSumm(p.minC, p.summ(p.minC)+4)
	m[s+1] = byte(freq)
	if byte(freq) > m[s+1-stateSize] {
		m.swap(s, s-stateSize)
		p.found = s - stateSize
		if freq > maxFreq {
			p.rescale()
		}
	}
	p.nextContext()
}

// update10 follows the first, most probable symbol of a list.
func (p *modelH) update10() {
	m, s := p.m, p.found
	freq := uint32(m[s+1])
	sum := p.summ(p.minC)
	p.prevSuccess = 0
	if 2*freq > sum {
		p.prevSuccess = 1
	}
	p.runLength += int32(p.prevSuccess)
	p.setSumm(p.minC, sum+4)
	freq += 4
	m[s+1] = byte(freq)
	if freq > maxFreq {
		p.rescale()
	}
	p.nextContext()
}

// update2 follows a symbol found after an escape.
func (p *modelH) update2() {
	m, s := p.m, p.found
	freq := int(m[s+1]) + 4
	p.runLength = p.initRL
	p.setSumm(p.minC, p.summ(p.minC)+4)
	m[s+1] = byte(freq)
	if freq > maxFreq {
		p.rescale()
	}
	p.update()
}

func hiBits(sym byte, bit uint) uint32 { return ((uint32(sym) + 0xC0) >> (8 - bit)) & (1 << bit) }

// binProb is the probability of the single symbol of the current context.
func (p *modelH) binProb() *uint16 {
	m, s := p.m, p.minC+2
	p.hiBitsFlag = hiBits(m[p.found], 3)
	i := p.prevSuccess + uint32(p.runLength>>26)&0x20 +
		uint32(binIndex[p.num(p.suffix(p.minC))-1]) +
		hiBits(m[s], 4) + p.hiBitsFlag
	return &p.binSumm[m[s+1]-1][i]
}

// binSuccess follows the single symbol of a context.
func (p *modelH) binSuccess() {
	s := p.minC + 2
	p.found = s
	p.prevSuccess = 1
	p.runLength++
	if p.m[s+1] < 128 {
		p.m[s+1]++
	}
	p.nextContext()
}
