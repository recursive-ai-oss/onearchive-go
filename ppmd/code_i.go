// Coding symbols with the variant I model, from Model.cpp of Dmitry Shkarin's
// PPMd var.I rev. 1 (public domain).

package ppmd

type decoderI struct {
	modelI
	rc rangeDecI
}

func (d *decoderI) decodeSymbol() int {
	p, rc := &d.modelI, &d.rc
	m := p.m
	p.newSymbol()
	c := p.maxC
	if p.num(c) != 0 {
		s := p.stats(c)
		total := p.summ(c)
		count, ok := rc.threshold(total)
		if !ok {
			return symDamage
		}
		hi := uint32(m[s+1])
		if count < hi {
			p.update10(c)
			rc.decode(0, hi)
		} else {
			p.prevSuccess = 0
			n := p.num(c)
			for {
				s += stateSize
				freq := uint32(m[s+1])
				hi += freq
				if count < hi {
					rc.decode(hi-freq, freq)
					p.update1(c, s)
					break
				}
				if n--; n == 0 {
					if hi >= total {
						return symDamage
					}
					rc.decode(hi, total-hi)
					p.escapeAll(c)
					break
				}
			}
		}
	} else {
		prob := p.binProb(c)
		pr := *prob
		rc.rng >>= 14
		if rc.rng == 0 {
			return symDamage
		}
		count := (rc.code - rc.low) / rc.rng
		if count < uint32(pr) {
			rc.decode(0, uint32(pr))
			*prob = pr + interval - meanOf(pr)
			p.binSuccess(c)
		} else {
			if count >= binScale {
				return symDamage
			}
			rc.decode(uint32(pr), binScale-uint32(pr))
			pr -= meanOf(pr)
			*prob = pr
			p.binEscape(c, pr)
		}
	}

	// Escape to shorter contexts until one codes the symbol.
	for p.found == 0 {
		rc.normalize()
		for {
			p.orderFall++
			if c = p.suffix(c); c == 0 {
				return symEnd
			}
			if p.num(c) != p.numMasked {
				break
			}
		}
		est, esc := p.escape(c)
		first, n := p.stats(c), p.num(c)+1
		var hi uint32
		for i, s := 0, first; i < n; i, s = i+1, s+stateSize {
			if p.mask[m[s]] != p.epoch {
				hi += uint32(m[s+1])
			}
		}
		total := esc + hi
		count, ok := rc.threshold(total)
		if !ok {
			return symDamage
		}
		if count < hi {
			s, sum := first, uint32(0)
			for {
				if p.mask[m[s]] != p.epoch {
					if sum += uint32(m[s+1]); count < sum {
						break
					}
				}
				s += stateSize
			}
			freq := uint32(m[s+1])
			rc.decode(sum-freq, freq)
			est.update()
			p.update2(c, s)
		} else {
			rc.decode(hi, total-hi)
			est.sum += uint16(total)
			p.escapeAll(c)
		}
	}
	sym := m[p.found]
	p.next(c)
	rc.normalize()
	return int(sym)
}

type encoderI struct {
	modelI
	rc rangeEncI
}

// encodeSymbol codes a byte, or with symEnd the end marker.
func (e *encoderI) encodeSymbol(symbol int) {
	p, rc := &e.modelI, &e.rc
	m := p.m
	p.newSymbol()
	c := p.maxC
	if p.num(c) != 0 {
		s := p.stats(c)
		total := p.summ(c)
		rc.rng /= total
		if int(m[s]) == symbol {
			freq := uint32(m[s+1])
			p.update10(c)
			rc.encode(0, freq)
		} else {
			p.prevSuccess = 0
			low := uint32(m[s+1])
			n := p.num(c)
			for {
				s += stateSize
				freq := uint32(m[s+1])
				if int(m[s]) == symbol {
					rc.encode(low, freq)
					p.update1(c, s)
					break
				}
				low += freq
				if n--; n == 0 {
					rc.encode(low, total-low)
					p.escapeAll(c)
					break
				}
			}
		}
	} else {
		prob := p.binProb(c)
		pr := *prob
		rc.rng >>= 14
		if int(m[c+2]) == symbol {
			rc.encode(0, uint32(pr))
			*prob = pr + interval - meanOf(pr)
			p.binSuccess(c)
		} else {
			rc.encode(uint32(pr), binScale-uint32(pr))
			pr -= meanOf(pr)
			*prob = pr
			p.binEscape(c, pr)
		}
	}

	for p.found == 0 {
		rc.normalize()
		for {
			p.orderFall++
			if c = p.suffix(c); c == 0 {
				return // the end marker
			}
			if p.num(c) != p.numMasked {
				break
			}
		}
		est, esc := p.escape(c)
		var sum, low, freq, found uint32
		for i, s := p.num(c)+1, p.stats(c); i > 0; i, s = i-1, s+stateSize {
			if p.mask[m[s]] != p.epoch {
				if int(m[s]) == symbol {
					found, low, freq = s, sum, uint32(m[s+1])
				}
				sum += uint32(m[s+1])
			}
		}
		total := esc + sum
		rc.rng /= total
		if found != 0 {
			rc.encode(low, freq)
			est.update()
			p.update2(c, found)
		} else {
			rc.encode(sum, esc)
			est.sum += uint16(total)
			p.escapeAll(c)
		}
	}
	p.next(c)
	rc.normalize()
}

func (d *decoderI) decodeInto(dst []byte) (int, int) {
	for n := range dst {
		if n > 0 && d.rc.in.pos == d.rc.in.end {
			return n, 0
		}
		sym := d.decodeSymbol()
		if d.rc.in.overrun {
			return n, symShort
		}
		if sym < 0 {
			return n, sym
		}
		dst[n] = byte(sym)
	}
	return len(dst), 0
}

func (e *encoderI) encodeAll(src []byte) {
	for _, c := range src {
		e.encodeSymbol(int(c))
	}
}
