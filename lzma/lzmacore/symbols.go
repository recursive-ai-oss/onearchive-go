package lzmacore

// The range decoder and the symbol loop follow the LZMA specification
// (lzma-specification.txt).

const (
	topValue = 1 << 24

	// LookAhead is more input than one symbol can use: at most 22 modelled bits
	// of under 7 bits of input each and 26 direct bits.
	LookAhead = 32
)

// rangeDecoder is passed by value so that it stays in registers. ip may pass
// the end of the input, which then reads as zeros; the symbol loop notices.
type rangeDecoder struct {
	rng, code uint32
	ip        int
}

func (r rangeDecoder) normalize(in []byte) rangeDecoder {
	if r.rng < topValue {
		r.rng <<= 8
		r.code <<= 8
		if uint(r.ip) < uint(len(in)) {
			r.code |= uint32(in[r.ip])
		}
		r.ip++
	}
	return r
}

// bit decodes one bit with an adaptive probability.
func (r rangeDecoder) bit(p *uint16) (rangeDecoder, uint32) {
	v := uint32(*p)
	bound := r.rng >> 11 * v
	if r.code < bound {
		r.rng = bound
		*p = uint16(v + (2048-v)>>5)
		return r, 0
	}
	r.rng -= bound
	r.code -= bound
	*p = uint16(v - v>>5)
	return r, 1
}

// treeBit is bit without a branch on the outcome, for bits that are hard to
// predict.
func (r rangeDecoder) treeBit(p *uint16) (rangeDecoder, uint32) {
	v := uint32(*p)
	bound := r.rng >> 11 * v
	// one is all ones when the bit is 1.
	one := uint32(int64(uint64(r.code)-uint64(bound))>>63) ^ 0xFFFFFFFF
	r.rng = bound + one&(r.rng-2*bound)
	r.code -= one & bound
	target := int32(2048 - one&(2048-31))
	*p = uint16(int32(v) + (target-int32(v))>>5)
	return r, one & 1
}

func decodeTree(r rangeDecoder, in []byte, probs []uint16) (rangeDecoder, uint32) {
	m := uint32(1)
	for int(m) < len(probs) {
		var b uint32
		r, b = r.treeBit(&probs[m])
		r = r.normalize(in)
		m = m<<1 | b
	}
	return r, m - uint32(len(probs))
}

// decodeReverse decodes bits bits, low first, in a tree of probs.
func decodeReverse(r rangeDecoder, in []byte, probs []uint16, bits uint32) (rangeDecoder, uint32) {
	m, symbol := uint32(1), uint32(0)
	for i := uint32(0); i < bits; i++ {
		var b uint32
		r, b = r.treeBit(&probs[m])
		r = r.normalize(in)
		m = m<<1 | b
		symbol |= b << i
	}
	return r, symbol
}

// direct decodes n bits of even odds, high first.
func (r rangeDecoder) direct(in []byte, n uint32) (rangeDecoder, uint32) {
	res := uint32(0)
	for ; n > 0; n-- {
		r.rng >>= 1
		r.code -= r.rng
		t := 0 - r.code>>31
		r.code += r.rng & t
		r = r.normalize(in)
		res = res<<1 + t + 1
	}
	return r, res
}

// decodeLength returns a match length minus 2.
func decodeLength(r rangeDecoder, in []byte, l *LengthModel, posState uint32) (rangeDecoder, int) {
	var b, v uint32
	r, b = r.bit(&l.Choice)
	r = r.normalize(in)
	if b == 0 {
		r, v = decodeTree(r, in, l.Low[posState&15][:])
		return r, int(v)
	}
	r, b = r.bit(&l.Choice2)
	r = r.normalize(in)
	if b == 0 {
		r, v = decodeTree(r, in, l.Mid[posState&15][:])
		return r, 8 + int(v)
	}
	r, v = decodeTree(r, in, l.High[:])
	return r, 16 + int(v)
}

func decodeDistance(r rangeDecoder, in []byte, m *Model, length int) (rangeDecoder, uint32) {
	var slot uint32
	r, slot = decodeTree(r, in, m.PosSlot[min(length, 3)][:])
	if slot < 4 {
		return r, slot
	}
	direct := slot>>1 - 1
	dist := (2 | slot&1) << direct
	var low uint32
	if slot < 14 {
		r, low = decodeReverse(r, in, m.PosDecoders[dist-slot:], direct)
		return r, dist + low
	}
	r, res := r.direct(in, direct-4)
	r, low = decodeReverse(r, in, m.Align[:], 4)
	return r, dist + res<<4 + low
}

// run is what one call of the symbol loop may do.
type run struct {
	in    []byte
	limit int   // stop when pos gets here
	end   int64 // hist at the declared end of the data; matches may not pass it
	final bool  // in holds all the input there is
	hard  bool  // limit cannot be raised: only an end may follow
	sized bool  // limit is the declared end, where the data may end without a marker
	// soft: the output is full but can grow. A symbol that needs room is kept
	// for the next run, so that growing waits until it is needed.
	soft bool
}

// decode runs the symbol loop. It returns the status and the number of input
// bytes used.
func (d *Decoder) decode(p run) (Status, int) {
	in := p.in
	buf := d.buf[:p.limit]
	pos := d.pos
	hist := d.hist
	state := d.state
	rep0, rep1, rep2, rep3 := d.rep0, d.rep1, d.rep2, d.rep3
	r := rangeDecoder{d.rng, d.code, 0}
	prev := d.prev
	pending := d.pending
	m := &d.model
	lit, wide := m.Literal, d.wide
	lc, lpMask, pbMask := d.lc, d.lpMask, d.pbMask
	// symPos is where the last symbol started writing.
	symPos := pos
	var st Status

	// Finish a match that did not fit last time.
	if d.held && pos < len(buf) {
		buf[pos] = prev
		pos++
		hist++
		d.held = false
		symPos = pos
	}
	if pending > 0 && pos < len(buf) {
		n := min(pending, len(buf)-pos)
		prev = copyMatch(d.buf, pos, int(rep0)+1, n)
		pos += n
		hist += int64(n)
		pending -= n
		symPos = pos
	}

loop:
	for {
		if p.final {
			if r.ip > len(in) {
				break
			}
		} else if r.ip > len(in)-LookAhead && pos < len(buf) {
			st = StatusNeedInput
			break
		}
		symPos = pos
		if pos >= len(buf) {
			if !p.hard && !(p.soft && pending == 0) {
				st = StatusMore
				break
			}
			if pending > 0 {
				st = StatusOverrun
				break
			}
			if p.sized && r.code == 0 {
				st = StatusEnd
				break
			}
			// A hard limit still lets the end marker be read.
			if !p.final && r.ip > len(in)-LookAhead {
				st = StatusNeedInput
				break
			}
		}

		posState := uint32(hist) & pbMask
		state2 := (state<<4 + posState) % (NumStates * MaxPosStates)
		var b uint32
		r, b = r.bit(&m.IsMatch[state2])
		r = r.normalize(in)
		if b == 0 {
			if pos >= len(buf) && !p.soft {
				st = StatusOverrun
				break
			}
			ctx := (uint32(hist)&lpMask)<<lc + uint32(prev)>>(8-lc)
			var probs *[LiteralSize]uint16
			if wide == nil {
				probs = (*[LiteralSize]uint16)(lit[LiteralSize*int(ctx):])
			} else if probs = wide[ctx]; probs == nil {
				probs = newLiteralContext()
				wide[ctx] = probs
			}
			symbol := uint32(1)
			if state >= 7 {
				i := pos - int(rep0) - 1
				if i < 0 {
					i += len(d.buf)
				}
				match := uint32(d.buf[i])
				offs := uint32(0x100)
				for symbol < 0x100 {
					match <<= 1
					matchBit := match & offs
					r, b = r.treeBit(&probs[offs+matchBit+symbol])
					r = r.normalize(in)
					symbol = symbol<<1 | b
					// offs drops to zero at the first bit that differs.
					offs &= ^(match ^ (0 - b))
				}
				state = uint32(State(state).AfterLiteral())
			} else {
				for symbol < 0x100 {
					r, b = r.treeBit(&probs[symbol&0xFF])
					r = r.normalize(in)
					symbol = symbol<<1 | b
				}
				state = uint32(State(state).AfterLiteral())
			}
			prev = byte(symbol)
			if pos >= len(buf) {
				d.held = true
				break
			}
			buf[pos] = prev
			pos++
			hist++
			continue
		}

		var length int
		r, b = r.bit(&m.IsRep[state%NumStates])
		r = r.normalize(in)
		if b == 0 {
			r, length = decodeLength(r, in, &m.Length, posState)
			var dist uint32
			r, dist = decodeDistance(r, in, m, length)
			if dist == MarkerDistance {
				st = StatusMarker
				break
			}
			if pos >= len(buf) && !p.soft {
				st = StatusOverrun
				break
			}
			rep3, rep2, rep1, rep0 = rep2, rep1, rep0, dist
			state = uint32(State(state).AfterMatch())
			if dist >= d.dictSize || int64(dist) >= hist {
				st = StatusDistance
				break
			}
		} else {
			if pos >= len(buf) && !p.soft {
				st = StatusOverrun
				break
			}
			if hist == 0 {
				st = StatusDistance
				break
			}
			r, b = r.bit(&m.IsRepG0[state%NumStates])
			r = r.normalize(in)
			if b == 0 {
				r, b = r.bit(&m.IsRep0Long[state2])
				r = r.normalize(in)
				if b == 0 {
					state = uint32(State(state).AfterShortRep())
					i := pos - int(rep0) - 1
					if i < 0 {
						i += len(d.buf)
					}
					if pos >= len(buf) {
						pending = 1
						continue
					}
					prev = d.buf[i]
					buf[pos] = prev
					pos++
					hist++
					continue
				}
			} else {
				var dist uint32
				r, b = r.bit(&m.IsRepG1[state%NumStates])
				r = r.normalize(in)
				if b == 0 {
					dist = rep1
				} else {
					r, b = r.bit(&m.IsRepG2[state%NumStates])
					r = r.normalize(in)
					if b == 0 {
						dist = rep2
					} else {
						dist = rep3
						rep3 = rep2
					}
					rep2 = rep1
				}
				rep1 = rep0
				rep0 = dist
			}
			r, length = decodeLength(r, in, &m.RepLength, posState)
			state = uint32(State(state).AfterRep())
		}

		length += 2
		if int64(length) > p.end-hist {
			st = StatusLength
			break loop
		}
		n := min(length, len(buf)-pos)
		if n > 0 {
			prev = copyMatch(d.buf, pos, int(rep0)+1, n)
		}
		pos += n
		hist += int64(n)
		pending = length - n
	}

	if r.ip > len(in) {
		// The last symbol was made of missing input: take it back.
		st = StatusTruncated
		hist -= int64(pos - symPos)
		pos, pending = symPos, 0
		r.ip = len(in)
	}
	d.pos, d.hist, d.state, d.prev, d.pending = pos, hist, state, prev, pending
	d.rep0, d.rep1, d.rep2, d.rep3 = rep0, rep1, rep2, rep3
	d.rng, d.code = r.rng, r.code
	return st, r.ip
}

// copyMatch copies n bytes, n at least 1, from dist back to buf[pos:], which is
// a ring of the whole of buf. It returns the last byte written.
func copyMatch(buf []byte, pos, dist, n int) byte {
	end := pos + n
	src := pos - dist
	if src < 0 {
		// The source starts in the older data at the top of the ring.
		src += len(buf)
		k := copy(buf[pos:end], buf[src:])
		pos += k
		src = 0
	}
	if dist >= 16 || dist >= end-pos {
		for pos < end {
			k := copy(buf[pos:end], buf[src:pos])
			pos += k
			src += k
		}
	} else {
		for ; pos < end; pos++ {
			buf[pos] = buf[src]
			src++
		}
	}
	return buf[end-1]
}
