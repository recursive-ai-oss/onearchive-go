package lzmacore

import "math/bits"

// Prices are costs in sixteenths of a bit, from integer arithmetic alone so
// that every machine chooses the same symbols.

// priceTable[p>>4] is the price of a bit of probability p/2048.
var priceTable = func() (t [128]uint32) {
	for i := range t {
		w := uint32(16*i + 8)
		// log2(w) with 8 fraction bits, by repeated squaring.
		n := bits.Len32(w) - 1
		y := uint64(w) << (31 - n)
		log := uint32(n)
		for range 8 {
			y = y * y >> 31
			log <<= 1
			if y >= 1<<32 {
				y >>= 1
				log |= 1
			}
		}
		t[i] = (11<<8 - log + 8) >> 4
	}
	return t
}()

// PriceUnitsPerBit is the unit of Price: a price of 16 is one bit.
const PriceUnitsPerBit = 16

// Price estimates what coding bit, 0 or 1, with the probability costs, in
// 1/PriceUnitsPerBit of a bit. Only the low 11 bits of probability count.
func Price(probability uint16, bit uint32) uint32 { return price(probability, bit&1) }

func price0(p uint16) uint32 { return priceTable[p>>4&127] }

func price1(p uint16) uint32 { return priceTable[(p^2047)>>4&127] }

func price(p uint16, bit uint32) uint32 { return priceTable[(uint32(p)^(0-bit)&2047)>>4&127] }

func treePrice(probs []uint16, v uint32) uint32 {
	sum := uint32(0)
	for m := v + uint32(len(probs)); m > 1; m >>= 1 {
		sum += price(probs[m>>1], m&1)
	}
	return sum
}

func reversePrice(probs []uint16, offset, v uint32, n int) uint32 {
	sum, m := uint32(0), uint32(1)
	for range n {
		b := v & 1
		v >>= 1
		sum += price(probs[offset+m], b)
		m = m<<1 | b
	}
	return sum
}

func literalPrice(probs []uint16, b, matchByte byte, matched bool) uint32 {
	probs = probs[:0x300]
	sum, m, offs, mb := uint32(0), uint32(1), uint32(0), uint32(matchByte)
	if matched {
		offs = 0x100
	}
	for i := 7; i >= 0; i-- {
		bit := uint32(b) >> i & 1
		mb <<= 1
		sum += price(probs[offs+mb&offs+m], bit)
		m = m<<1 | bit
		offs &= ^(mb ^ (0 - bit))
	}
	return sum
}

const (
	lengths = MaxMatch - 1 // lengths 2 to 273
	// nearDistances have a price of their own.
	nearDistances = 128
)

// prices are tables of the model's costs, rebuilt now and then.
type prices struct {
	length, repLength [MaxPosStates][lengths]uint32
	slot              [4][64]uint32 // with the direct bits of far slots
	near              [4][nearDistances]uint32
	align             [16]uint32
}

func lenPrices(t *[MaxPosStates][lengths]uint32, l *LengthModel, posStates int) {
	a := price0(l.Choice)
	b := price1(l.Choice) + price0(l.Choice2)
	c := price1(l.Choice) + price1(l.Choice2)
	var high [lengths - 16]uint32
	for i := range high {
		high[i] = c + treePrice(l.High[:], uint32(i))
	}
	for ps := range posStates {
		row := &t[ps&15]
		for i := range uint32(8) {
			row[i] = a + treePrice(l.Low[ps&15][:], i)
			row[8+i] = b + treePrice(l.Mid[ps&15][:], i)
		}
		copy(row[16:], high[:])
	}
}

func (p *prices) update(m *Model, posStates int) {
	lenPrices(&p.length, &m.Length, posStates)
	lenPrices(&p.repLength, &m.RepLength, posStates)
	for i := range p.align {
		p.align[i] = reversePrice(m.Align[:], 0, uint32(i), 4)
	}
	for ls := range p.slot {
		for slot := range uint32(64) {
			v := treePrice(m.PosSlot[ls][:], slot)
			if slot >= 14 {
				v += (slot>>1 - 5) * 16
			}
			p.slot[ls][slot] = v
		}
		for d := range uint32(nearDistances) {
			slot := distSlot(d)
			v := p.slot[ls][slot]
			if slot >= 4 {
				footer := int(slot>>1) - 1
				base := (2 | slot&1) << footer
				if slot < 14 {
					v += reversePrice(m.PosDecoders[:], base-slot, d-base, footer)
				} else {
					v += p.align[d&15]
				}
			}
			p.near[ls][d] = v
		}
	}
}

// distance is the price of a zero-based distance for a match of the given
// length.
func (p *prices) distance(d uint32, length int) uint32 {
	ls := min(length-2, 3) & 3
	if d < nearDistances {
		return p.near[ls][d]
	}
	return p.slot[ls][distSlot(d)&63] + p.align[d&15]
}
