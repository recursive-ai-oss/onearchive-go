package lzmadec

// The model, the range decoder and the symbol loop follow the LZMA
// specification (lzma-specification.txt).

const (
	numStates    = 12
	posStatesMax = 16
	probInit     = 1 << 10
	topValue     = 1 << 24
	markerDist   = 0xFFFFFFFF

	// margin is more input than one symbol can use: at most 22 modelled bits
	// of under 7 bits of input each and 26 direct bits.
	margin = 32
)

type lenModel struct {
	choice, choice2 uint16
	low, mid        [posStatesMax][8]uint16
	high            [256]uint16
}

type model struct {
	isMatch    [numStates * posStatesMax]uint16
	isRep0Long [numStates * posStatesMax]uint16
	isRep      [numStates]uint16
	isRepG0    [numStates]uint16
	isRepG1    [numStates]uint16
	isRepG2    [numStates]uint16
	posSlot    [4][64]uint16
	// posDecoders holds the reverse trees of slots 4 to 13; a slot's tree
	// starts at its base distance minus the slot.
	posDecoders [128]uint16
	align       [16]uint16
	length      lenModel
	repLength   lenModel
}

func initProbs(p []uint16) {
	for i := range p {
		p[i] = probInit
	}
}

func (l *lenModel) init() {
	l.choice, l.choice2 = probInit, probInit
	for i := range l.low {
		initProbs(l.low[i][:])
		initProbs(l.mid[i][:])
	}
	initProbs(l.high[:])
}

func (m *model) init() {
	initProbs(m.isMatch[:])
	initProbs(m.isRep0Long[:])
	initProbs(m.isRep[:])
	initProbs(m.isRepG0[:])
	initProbs(m.isRepG1[:])
	initProbs(m.isRepG2[:])
	for i := range m.posSlot {
		initProbs(m.posSlot[i][:])
	}
	initProbs(m.posDecoders[:])
	initProbs(m.align[:])
	m.length.init()
	m.repLength.init()
}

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

func decodeReverse(r rangeDecoder, in []byte, probs []uint16, offset, bits uint32) (rangeDecoder, uint32) {
	m, symbol := uint32(1), uint32(0)
	for i := uint32(0); i < bits; i++ {
		var b uint32
		r, b = r.treeBit(&probs[(offset+m)&127])
		r = r.normalize(in)
		m = m<<1 | b
		symbol |= b << i
	}
	return r, symbol
}

// decodeLength returns a match length minus 2.
func decodeLength(r rangeDecoder, in []byte, l *lenModel, posState uint32) (rangeDecoder, int) {
	var b, v uint32
	r, b = r.bit(&l.choice)
	r = r.normalize(in)
	if b == 0 {
		r, v = decodeTree(r, in, l.low[posState&15][:])
		return r, int(v)
	}
	r, b = r.bit(&l.choice2)
	r = r.normalize(in)
	if b == 0 {
		r, v = decodeTree(r, in, l.mid[posState&15][:])
		return r, 8 + int(v)
	}
	r, v = decodeTree(r, in, l.high[:])
	return r, 16 + int(v)
}

func decodeDistance(r rangeDecoder, in []byte, m *model, length int) (rangeDecoder, uint32) {
	var slot uint32
	r, slot = decodeTree(r, in, m.posSlot[min(length, 3)][:])
	if slot < 4 {
		return r, slot
	}
	direct := slot>>1 - 1
	dist := (2 | slot&1) << direct
	var low uint32
	if slot < 14 {
		r, low = decodeReverse(r, in, m.posDecoders[:], dist-slot, direct)
		return r, dist + low
	}
	res := uint32(0)
	for i := direct - 4; i > 0; i-- {
		r.rng >>= 1
		r.code -= r.rng
		t := 0 - r.code>>31
		r.code += r.rng & t
		r = r.normalize(in)
		res = res<<1 + t + 1
	}
	dist += res << 4
	mm := uint32(1)
	for i := 0; i < 4; i++ {
		var b uint32
		r, b = r.treeBit(&m.align[mm&15])
		r = r.normalize(in)
		mm = mm<<1 | b
		low |= b << i
	}
	return r, dist + low
}

type status uint8

const (
	stFull      status = iota // the limit was reached; there may be more
	stNeedInput               // too little input is buffered for a symbol
	stEnd                     // the declared size was reached and the coder is finished
	stMarker                  // end marker
	stOver                    // output is needed past a hard limit
	stDistance                // a match reaches before the data or the dictionary
	stLength                  // a match runs past the declared size
	stTruncated               // the input ended inside a symbol
)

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
func (d *Decoder) decode(p run) (status, int) {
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
	lit := d.lit
	lc, lpMask, pbMask := d.lc, d.lpMask, d.pbMask
	// symPos is where the last symbol started writing.
	symPos := pos
	var st status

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
		} else if r.ip > len(in)-margin && pos < len(buf) {
			st = stNeedInput
			break
		}
		symPos = pos
		if pos >= len(buf) {
			if !p.hard && !(p.soft && pending == 0) {
				st = stFull
				break
			}
			if pending > 0 {
				st = stOver
				break
			}
			if p.sized && r.code == 0 {
				st = stEnd
				break
			}
			// A hard limit still lets the end marker be read.
			if !p.final && r.ip > len(in)-margin {
				st = stNeedInput
				break
			}
		}

		posState := uint32(hist) & pbMask
		state2 := (state<<4 + posState) % (numStates * posStatesMax)
		var b uint32
		r, b = r.bit(&m.isMatch[state2])
		r = r.normalize(in)
		if b == 0 {
			if pos >= len(buf) && !p.soft {
				st = stOver
				break
			}
			ctx := (uint32(hist)&lpMask)<<lc + uint32(prev)>>(8-lc)
			probs := (*[0x300]uint16)(lit[0x300*int(ctx):])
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
				if state < 10 {
					state -= 3
				} else {
					state -= 6
				}
			} else {
				for symbol < 0x100 {
					r, b = r.treeBit(&probs[symbol&0xFF])
					r = r.normalize(in)
					symbol = symbol<<1 | b
				}
				if state < 4 {
					state = 0
				} else {
					state -= 3
				}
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
		r, b = r.bit(&m.isRep[state%numStates])
		r = r.normalize(in)
		if b == 0 {
			r, length = decodeLength(r, in, &m.length, posState)
			var dist uint32
			r, dist = decodeDistance(r, in, m, length)
			if dist == markerDist {
				st = stMarker
				break
			}
			if pos >= len(buf) && !p.soft {
				st = stOver
				break
			}
			rep3, rep2, rep1, rep0 = rep2, rep1, rep0, dist
			if state < 7 {
				state = 7
			} else {
				state = 10
			}
			if dist >= d.dictSize || int64(dist) >= hist {
				st = stDistance
				break
			}
		} else {
			if pos >= len(buf) && !p.soft {
				st = stOver
				break
			}
			if hist == 0 {
				st = stDistance
				break
			}
			r, b = r.bit(&m.isRepG0[state%numStates])
			r = r.normalize(in)
			if b == 0 {
				r, b = r.bit(&m.isRep0Long[state2])
				r = r.normalize(in)
				if b == 0 {
					if state < 7 {
						state = 9
					} else {
						state = 11
					}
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
				r, b = r.bit(&m.isRepG1[state%numStates])
				r = r.normalize(in)
				if b == 0 {
					dist = rep1
				} else {
					r, b = r.bit(&m.isRepG2[state%numStates])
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
			r, length = decodeLength(r, in, &m.repLength, posState)
			if state < 7 {
				state = 8
			} else {
				state = 11
			}
		}

		length += 2
		if int64(length) > p.end-hist {
			st = stLength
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
		st = stTruncated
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
