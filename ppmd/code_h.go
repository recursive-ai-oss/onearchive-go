// Coding symbols with the variant H model, from Ppmd7Dec.c and Ppmd7Enc.c of
// the LZMA SDK (Igor Pavlov, public domain), after Dmitry Shkarin's PPMd var.H.

package ppmd

// The results of decoding a symbol other than a byte.
const (
	symEnd    = -1 // the end marker
	symDamage = -2 // no encoder wrote this
	symShort  = -3 // the input ended
)

type decoderH struct {
	modelH
	rc rangeDecH
}

// exclude masks the symbols of the current context.
func (p *modelH) exclude() {
	s := p.stats(p.minC)
	for range p.num(p.minC) {
		p.mask[p.m[s]] = 0
		s += stateSize
	}
}

func (p *modelH) maskAll() {
	for i := range p.mask {
		p.mask[i] = 0xFF
	}
}

func (d *decoderH) decodeSymbol() int {
	p, rc := &d.modelH, &d.rc
	m := p.m
	if p.num(p.minC) != 1 {
		s := p.stats(p.minC)
		total := p.summ(p.minC)
		count, ok := rc.threshold(total)
		if !ok {
			return symDamage
		}
		hi := uint32(m[s+1])
		if count < hi {
			rc.decode(0, hi)
			rc.normalize()
			p.found = s
			sym := m[s]
			p.update10()
			return int(sym)
		}
		p.prevSuccess = 0
		for range p.num(p.minC) - 1 {
			s += stateSize
			freq := uint32(m[s+1])
			hi += freq
			if count < hi {
				rc.decode(hi-freq, freq)
				rc.normalize()
				p.found = s
				sym := m[s]
				p.update1()
				return int(sym)
			}
		}
		if count >= total {
			return symDamage
		}
		rc.decode(hi, total-hi)
		p.hiBitsFlag = hiBits(m[p.found], 3)
		p.maskAll()
		p.exclude()
	} else {
		s := p.minC + 2
		prob := p.binProb()
		pr := *prob
		bound := (rc.rng >> 14) * uint32(pr)
		pr -= meanOf(pr)
		if rc.code < bound {
			*prob = pr + interval
			rc.rng = bound
			rc.normalize()
			sym := m[s]
			p.binSuccess()
			return int(sym)
		}
		*prob = pr
		p.initEsc = uint32(escapeOf[pr>>10&15])
		rc.code -= bound
		rc.rng -= bound
		p.maskAll()
		p.mask[m[s]] = 0
		p.prevSuccess = 0
	}

	// Escape to shorter contexts until one codes the symbol.
	for {
		rc.normalize()
		mc := p.minC
		masked := p.num(mc)
		for {
			p.orderFall++
			if p.suffix(mc) == 0 {
				return symEnd
			}
			mc = p.suffix(mc)
			if p.num(mc) != masked {
				break
			}
		}
		p.minC = mc
		first, n := p.stats(mc), p.num(mc)
		var hi uint32
		for i, s := 0, first; i < n; i, s = i+1, s+stateSize {
			hi += uint32(m[s+1] & p.mask[m[s]])
		}
		est, esc := p.escape(masked)
		total := esc + hi
		count, ok := rc.threshold(total)
		if !ok {
			return symDamage
		}
		if count < hi {
			s, sum := first, uint32(0)
			for {
				sum += uint32(m[s+1] & p.mask[m[s]])
				if count < sum {
					break
				}
				s += stateSize
			}
			freq := uint32(m[s+1])
			rc.decode(sum-freq, freq)
			rc.normalize()
			est.update()
			p.found = s
			sym := m[s]
			p.update2()
			return int(sym)
		}
		if count >= total {
			return symDamage
		}
		rc.decode(hi, total-hi)
		est.sum += uint16(total)
		p.exclude()
	}
}

type encoderH struct {
	modelH
	rc rangeEncH
}

// encodeSymbol codes a byte, or with symEnd the end marker.
func (e *encoderH) encodeSymbol(symbol int) {
	p, rc := &e.modelH, &e.rc
	m := p.m
	if p.num(p.minC) != 1 {
		s := p.stats(p.minC)
		rc.rng /= p.summ(p.minC)
		if int(m[s]) == symbol {
			rc.encode(0, uint32(m[s+1]))
			rc.normalize()
			p.found = s
			p.update10()
			return
		}
		p.prevSuccess = 0
		sum := uint32(m[s+1])
		for range p.num(p.minC) - 1 {
			s += stateSize
			if int(m[s]) == symbol {
				rc.encode(sum, uint32(m[s+1]))
				rc.normalize()
				p.found = s
				p.update1()
				return
			}
			sum += uint32(m[s+1])
		}
		rc.encode(sum, p.summ(p.minC)-sum)
		p.hiBitsFlag = hiBits(m[p.found], 3)
		p.maskAll()
		p.exclude()
	} else {
		s := p.minC + 2
		prob := p.binProb()
		pr := *prob
		bound := (rc.rng >> 14) * uint32(pr)
		pr -= meanOf(pr)
		if int(m[s]) == symbol {
			*prob = pr + interval
			rc.rng = bound
			rc.normalize()
			p.binSuccess()
			return
		}
		*prob = pr
		p.initEsc = uint32(escapeOf[pr>>10&15])
		rc.low += uint64(bound)
		rc.rng -= bound
		p.maskAll()
		p.mask[m[s]] = 0
		p.prevSuccess = 0
	}

	for {
		rc.normalize()
		mc := p.minC
		masked := p.num(mc)
		for {
			p.orderFall++
			if p.suffix(mc) == 0 {
				return // the end marker
			}
			mc = p.suffix(mc)
			if p.num(mc) != masked {
				break
			}
		}
		p.minC = mc
		est, esc := p.escape(masked)
		var sum, low, freq uint32
		found := uint32(0)
		for i, s := p.num(mc), p.stats(mc); i > 0; i, s = i-1, s+stateSize {
			if int(m[s]) == symbol {
				found, low, freq = s, sum, uint32(m[s+1])
			}
			sum += uint32(m[s+1] & p.mask[m[s]])
		}
		total := sum + esc
		rc.rng /= total
		if found != 0 {
			rc.encode(low, freq)
			rc.normalize()
			est.update()
			p.found = found
			p.update2()
			return
		}
		rc.encode(sum, esc)
		est.sum += uint16(total)
		p.exclude()
	}
}

// decodeInto decodes symbols into dst and returns how many, and a negative
// status if it stopped for another reason than a full dst or an empty input
// buffer.
func (d *decoderH) decodeInto(dst []byte) (int, int) {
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

func (e *encoderH) encodeAll(src []byte) {
	for _, c := range src {
		e.encodeSymbol(int(c))
	}
}
