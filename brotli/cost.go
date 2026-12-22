package brotli

import "math/bits"

// Every cost the encoder compares is an integer, so that the same input gives
// the same bytes on every machine. Costs are in 1/256 bit.
const costOne = 256

// log2Fraction[i] is log2(1+i/256) in 1/256 units, computed by repeated
// squaring.
var log2Fraction = func() (t [256]uint32) {
	for i := range t {
		x := uint64(256+i) << 22 // 1.i with 30 fraction bits
		f := uint32(0)
		for range 12 {
			x = x * x >> 30
			f <<= 1
			if x >= 2<<30 {
				x >>= 1
				f |= 1
			}
		}
		t[i] = (f + 8) >> 4
	}
	return
}()

// log2 returns log2(v) in 1/256 units, for v > 0.
func log2(v uint32) uint32 {
	n := bits.Len32(v) - 1
	return uint32(n)<<8 + log2Fraction[uint8(uint64(v)<<8>>(n&31))]
}

// histogramBits estimates the cost of coding the counted symbols with a prefix
// code of their own, its description included.
func histogramBits(h []uint32) int64 {
	var total uint32
	var sum uint64
	used := 0
	for _, c := range h {
		if c != 0 {
			total += c
			sum += uint64(c) * uint64(log2(c))
			used++
		}
	}
	switch used {
	case 0:
		return 0
	case 1:
		return 12 * costOne
	}
	bits := int64(uint64(total)*uint64(log2(total))) - int64(sum)
	// No symbol costs less than one bit.
	bits = max(bits, int64(total)*costOne)
	return bits + int64(20+4*used)*costOne
}

// symbolCosts fills cost with the price of each symbol in a code made for the
// counts h.
func symbolCosts(cost []uint32, h []uint32) {
	var total uint32
	for _, c := range h {
		total += c
	}
	if total == 0 {
		total = 1
	}
	all := log2(total)
	for i, c := range h {
		if c == 0 {
			cost[i] = all + 2*costOne
		} else {
			cost[i] = max(all-log2(c), costOne/2)
		}
	}
}
