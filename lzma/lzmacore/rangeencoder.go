package lzmacore

import "math/bits"

// RangeEncoder is the range coder of the LZMA specification, writing: it
// appends the coded bytes to a buffer. Call Reset, or use NewRangeEncoder,
// before coding; then code, Flush once, and take Bytes.
//
// Probabilities are 11-bit values in uint16s that start at ProbInit and adapt
// with each bit coded with them. A RangeDecoder reads the values back by making
// the same calls in the same order with probabilities of its own.
type RangeEncoder struct {
	// low has 33 bits: a carry out of the low 32 is added into the bytes not
	// yet written, which are cache and then pending-1 bytes of 0xFF.
	low     uint64
	rng     uint32
	cache   byte
	pending int
	out     []byte
}

// NewRangeEncoder returns an encoder that appends to dst, which may be nil.
func NewRangeEncoder(dst []byte) *RangeEncoder {
	r := new(RangeEncoder)
	r.Reset(dst)
	return r
}

// Reset starts a new range coded stream, appended to dst.
func (r *RangeEncoder) Reset(dst []byte) {
	r.restart()
	r.out = dst
}

func (r *RangeEncoder) restart() {
	r.low, r.rng, r.cache, r.pending = 0, 0xFFFFFFFF, 0, 1
}

// Bytes returns the buffer: what was given to Reset and the bytes written
// since. Some of what has been coded stays inside until Flush.
func (r *RangeEncoder) Bytes() []byte { return r.out }

// Discard empties the buffer, keeping its memory and the state of the stream,
// for a caller that has copied Bytes elsewhere.
func (r *RangeEncoder) Discard() { r.out = r.out[:0] }

// Size is the length Bytes will have at least, once flushed.
func (r *RangeEncoder) Size() int { return len(r.out) + r.pending + 4 }

func (r *RangeEncoder) shiftLow() {
	if uint32(r.low) < 0xFF000000 || r.low>>32 != 0 {
		carry := byte(r.low >> 32)
		b := r.cache
		for ; r.pending > 0; r.pending-- {
			r.out = append(r.out, b+carry)
			b = 0xFF
		}
		r.cache = byte(r.low >> 24)
	}
	r.pending++
	r.low = uint64(uint32(r.low) << 8)
}

// Flush writes out everything coded, which ends the stream: call Reset before
// coding more.
func (r *RangeEncoder) Flush() {
	for range 5 {
		r.shiftLow()
	}
}

// Bit codes b, 0 or 1, with the probability at p and adapts it. p must be
// between 1 and 2047, which adapting keeps it.
func (r *RangeEncoder) Bit(p *uint16, b uint32) {
	v := uint32(*p)
	bound := r.rng >> 11 * v
	if b == 0 {
		r.rng = bound
		*p = uint16(v + (2048-v)>>5)
	} else {
		r.low += uint64(bound)
		r.rng -= bound
		*p = uint16(v - v>>5)
	}
	if r.rng < topValue {
		r.rng <<= 8
		r.shiftLow()
	}
}

// DirectBits codes the low n bits of v, at most 32, high first, with even
// odds.
func (r *RangeEncoder) DirectBits(v uint32, n int) {
	n = min(n, 32)
	for n--; n >= 0; n-- {
		r.rng >>= 1
		if v>>n&1 != 0 {
			r.low += uint64(r.rng)
		}
		if r.rng < topValue {
			r.rng <<= 8
			r.shiftLow()
		}
	}
}

// Tree codes v, high bit first, in the binary tree of probabilities probs,
// whose length is the number of values, a power of two; higher bits of v are
// ignored. probs[0] is not used.
func (r *RangeEncoder) Tree(probs []uint16, v uint32) {
	// As Bit, with the range kept in a register over the bits.
	rng := r.rng
	m := uint32(1)
	for i := bits.Len(uint(len(probs))) - 2; i >= 0; i-- {
		b := v >> i & 1
		p := &probs[m]
		x := uint32(*p)
		bound := rng >> 11 * x
		if b == 0 {
			rng = bound
			*p = uint16(x + (2048-x)>>5)
		} else {
			r.low += uint64(bound)
			rng -= bound
			*p = uint16(x - x>>5)
		}
		if rng < topValue {
			rng <<= 8
			r.shiftLow()
		}
		m = m<<1 | b
	}
	r.rng = rng
}

// ReverseTree codes the low n bits of v, low bit first, in a binary tree of
// probabilities. It uses probs[1] to probs[1<<n-1]; if probs has not 1<<n
// entries, or n is over 32, nothing is coded.
func (r *RangeEncoder) ReverseTree(probs []uint16, v uint32, n int) {
	if n > 32 || n > 0 && uint64(len(probs)) < 1<<n {
		return
	}
	m := uint32(1)
	for range n {
		b := v & 1
		v >>= 1
		r.Bit(&probs[m], b)
		m = m<<1 | b
	}
}

func (r *RangeEncoder) length(l *LengthModel, v, posState uint32) {
	switch {
	case v < 8:
		r.Bit(&l.Choice, 0)
		r.Tree(l.Low[posState&15][:], v)
	case v < 16:
		r.Bit(&l.Choice, 1)
		r.Bit(&l.Choice2, 0)
		r.Tree(l.Mid[posState&15][:], v-8)
	default:
		r.Bit(&l.Choice, 1)
		r.Bit(&l.Choice2, 1)
		r.Tree(l.High[:], v-16)
	}
}

// distSlot is the slot of a zero-based distance.
func distSlot(d uint32) uint32 {
	if d < 4 {
		return d
	}
	n := uint32(bits.Len32(d) - 1)
	return n<<1 | d>>(n-1)&1
}

func (r *RangeEncoder) distance(m *Model, d, lenState uint32) {
	slot := distSlot(d)
	r.Tree(m.PosSlot[lenState&3][:], slot)
	if slot < 4 {
		return
	}
	footer := int(slot>>1) - 1
	base := (2 | slot&1) << footer
	rest := d - base
	if slot < 14 {
		r.ReverseTree(m.PosDecoders[base-slot:], rest, footer)
		return
	}
	r.DirectBits(rest>>4, footer-4)
	r.ReverseTree(m.Align[:], rest, 4)
}

// literalBits codes b in the literal table probs; matchByte is used after a
// match.
func (r *RangeEncoder) literalBits(probs []uint16, b, matchByte byte, matched bool) {
	probs = probs[:0x300]
	m := uint32(1)
	offs := uint32(0)
	mb := uint32(matchByte)
	if matched {
		offs = 0x100
	}
	rng := r.rng // as in Tree
	for i := 7; i >= 0; i-- {
		bit := uint32(b) >> i & 1
		mb <<= 1
		p := &probs[offs+mb&offs+m]
		x := uint32(*p)
		bound := rng >> 11 * x
		if bit == 0 {
			rng = bound
			*p = uint16(x + (2048-x)>>5)
		} else {
			r.low += uint64(bound)
			rng -= bound
			*p = uint16(x - x>>5)
		}
		if rng < topValue {
			rng <<= 8
			r.shiftLow()
		}
		m = m<<1 | bit
		// offs drops to zero at the first bit that differs.
		offs &= ^(mb ^ (0 - bit))
	}
	r.rng = rng
}
