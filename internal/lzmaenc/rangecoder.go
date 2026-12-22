package lzmaenc

import "math/bits"

// The probability layout and the symbol coding are the decoder's, as in the
// LZMA specification, run backwards.

const (
	numStates    = 12
	posStatesMax = 16
	probInit     = 1 << 10
	topValue     = 1 << 24
	markerDist   = 0xFFFFFFFF // zero-based, as coded
)

type lenModel struct {
	choice, choice2 uint16
	low, mid        [posStatesMax][8]uint16
	high            [256]uint16
}

type model struct {
	isMatch     [numStates * posStatesMax]uint16
	isRep0Long  [numStates * posStatesMax]uint16
	isRep       [numStates]uint16
	isRepG0     [numStates]uint16
	isRepG1     [numStates]uint16
	isRepG2     [numStates]uint16
	posSlot     [4][64]uint16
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

// rangeEncoder appends to out. low has 33 bits: a carry out of the low 32 is
// added into the bytes not yet written, which are cache and then pending-1
// bytes of 0xFF.
type rangeEncoder struct {
	low     uint64
	rng     uint32
	cache   byte
	pending int
	out     []byte
}

func (r *rangeEncoder) reset() {
	r.low, r.rng, r.cache, r.pending = 0, 0xFFFFFFFF, 0, 1
}

// size is the length out will have at least, once flushed.
func (r *rangeEncoder) size() int { return len(r.out) + r.pending + 4 }

func (r *rangeEncoder) shiftLow() {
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

func (r *rangeEncoder) flush() {
	for range 5 {
		r.shiftLow()
	}
}

func (r *rangeEncoder) bit(p *uint16, b uint32) {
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

// direct codes the low n bits of v, high first, with even odds.
func (r *rangeEncoder) direct(v uint32, n int) {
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

// tree codes the bits of v, high first, in a tree of len(probs) leaves.
func (r *rangeEncoder) tree(probs []uint16, v uint32) {
	m := uint32(1)
	for i := bits.Len(uint(len(probs))) - 2; i >= 0; i-- {
		b := v >> i & 1
		r.bit(&probs[m], b)
		m = m<<1 | b
	}
}

// reverse codes the low n bits of v, low first; node m is probs[offset+m].
func (r *rangeEncoder) reverse(probs []uint16, offset, v uint32, n int) {
	m := uint32(1)
	for range n {
		b := v & 1
		v >>= 1
		r.bit(&probs[offset+m], b)
		m = m<<1 | b
	}
}

func (r *rangeEncoder) length(l *lenModel, v, posState uint32) {
	switch {
	case v < 8:
		r.bit(&l.choice, 0)
		r.tree(l.low[posState&15][:], v)
	case v < 16:
		r.bit(&l.choice, 1)
		r.bit(&l.choice2, 0)
		r.tree(l.mid[posState&15][:], v-8)
	default:
		r.bit(&l.choice, 1)
		r.bit(&l.choice2, 1)
		r.tree(l.high[:], v-16)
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

func (r *rangeEncoder) distance(m *model, d, lenState uint32) {
	slot := distSlot(d)
	r.tree(m.posSlot[lenState&3][:], slot)
	if slot < 4 {
		return
	}
	footer := int(slot>>1) - 1
	base := (2 | slot&1) << footer
	rest := d - base
	if slot < 14 {
		r.reverse(m.posDecoders[:], base-slot, rest, footer)
		return
	}
	r.direct(rest>>4, footer-4)
	r.reverse(m.align[:], 0, rest&15, 4)
}

// literalBits codes b in the literal table probs; matchByte is used after a
// match.
func (r *rangeEncoder) literalBits(probs []uint16, b, matchByte byte, matched bool) {
	probs = probs[:0x300]
	m := uint32(1)
	offs := uint32(0)
	mb := uint32(matchByte)
	if matched {
		offs = 0x100
	}
	for i := 7; i >= 0; i-- {
		bit := uint32(b) >> i & 1
		mb <<= 1
		r.bit(&probs[offs+mb&offs+m], bit)
		m = m<<1 | bit
		// offs drops to zero at the first bit that differs.
		offs &= ^(mb ^ (0 - bit))
	}
}
