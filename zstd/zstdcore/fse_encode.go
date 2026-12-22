package zstdcore

import (
	"errors"
	"math/bits"
)

// bitWriter appends a bitstream of RFC 8878 section 4: bits fill each byte from
// its low end, and a marker bit closes the stream. A decoder reads it from the
// end, so what it needs first is written last.
type bitWriter struct {
	out []byte
	acc uint64
	n   uint
}

// add appends the low k bits of v, at most 32.
func (w *bitWriter) add(v uint32, k uint) {
	w.acc |= uint64(v) & (1<<k - 1) << (w.n & 63)
	w.n += k
	if w.n >= 32 {
		w.out = append(w.out, byte(w.acc), byte(w.acc>>8), byte(w.acc>>16), byte(w.acc>>24))
		w.acc >>= 32
		w.n -= 32
	}
}

// finish writes what is left, without a marker.
func (w *bitWriter) finish() []byte {
	for ; w.n > 0; w.n -= min(w.n, 8) {
		w.out = append(w.out, byte(w.acc))
		w.acc >>= 8
	}
	return w.out
}

// close writes the marker bit and returns the stream.
func (w *bitWriter) close() []byte {
	w.add(1, 1)
	return w.finish()
}

// EncodingTable is the encoding side of an FSE table: a state is in
// [1<<log, 2<<log) and stands for the decoder's state log bits below it.
type EncodingTable struct {
	log    uint
	states [1 << maxLLLog]uint16 // the states of each symbol, symbol by symbol
	symbol [256]struct {
		deltaBits uint32
		deltaFind int32
		first     uint16 // the state whose update takes the most bits
	}
	norm [256]int16
	last int // the highest symbol of norm
}

// build fills e from a distribution that sums to 1<<log, with at most
// len(e.norm) symbols.
func (e *EncodingTable) build(norm []int16, log uint) {
	var symbols [1 << maxLLLog]uint8
	var next [256]uint16
	size := 1 << log
	spread(symbols[:size], next[:], norm)
	e.log = log
	clear(e.norm[:])
	copy(e.norm[:], norm)
	e.last = len(norm) - 1
	for e.last > 0 && norm[e.last] == 0 {
		e.last--
	}
	var cumulative [257]int
	at := 0
	for s, p := range norm {
		cumulative[s] = at
		at += int(max(p, -p))
	}
	for i, s := range symbols[:size] {
		e.states[cumulative[s]] = uint16(size + i)
		cumulative[s]++
	}
	at = 0
	for s, p := range norm {
		n := int(max(p, -p))
		if n == 0 {
			continue
		}
		// Encoding takes maxBits bits from states of at least n<<maxBits,
		// and one less from the others.
		maxBits := log
		if n > 1 {
			maxBits = log - uint(bits.Len(uint(n-1))-1)
		}
		t := &e.symbol[s]
		t.deltaBits = uint32(maxBits<<16) - uint32(n<<maxBits)
		t.deltaFind = int32(at - n)
		t.first = e.states[at]
		at += n
	}
}

// single makes e the table of RLE mode: one state, no bits.
func (e *EncodingTable) single(sym int) {
	e.log = 0
	clear(e.norm[:])
	e.norm[sym] = 1
	e.last = sym
	e.states[0] = 1
	e.symbol[sym].deltaBits = 0
	e.symbol[sym].deltaFind = -1
	e.symbol[sym].first = 1
}

// encode writes the bits that lead the decoder from a state of sym to state,
// and returns that state.
func (e *EncodingTable) encode(w *bitWriter, state uint32, sym uint8) uint32 {
	t := &e.symbol[sym]
	n := uint((state + t.deltaBits) >> 16)
	w.add(state, n)
	return uint32(e.states[int32(state>>(n&31))+t.deltaFind])
}

// fracTable holds, for each i, a fraction in 1/256 found by squaring, with
// point bits after the binary point of a 64-bit product.
func fracTable(point uint) (t [256]uint8) {
	for i := range t {
		// Squaring a number in [1, 2) shifts one bit of its logarithm out.
		x := uint64(256+i) << (point - 8)
		var f uint32
		for range 9 {
			x = x * x >> point
			f <<= 1
			if x >= 2<<point {
				f |= 1
				x >>= 1
			}
		}
		t[i] = uint8(min((f+1)/2, 255))
	}
	return t
}

// fracLog2 is the fraction of log2(1 + i/256) in 1/256 bit. roughLog2 is what
// the encoder's choices are made with: with 32 bits after the point the square
// does not fit, so its values are only near the logarithm. Changing them changes
// compressed output.
var fracLog2, roughLog2 = fracTable(31), fracTable(32)

// log2 returns the estimate of the base 2 logarithm of v, at least 1, in 1/256
// bit that the encoder uses.
func log2(v uint32) uint32 { return logBy(&roughLog2, v) }

func logBy(frac *[256]uint8, v uint32) uint32 {
	h := uint(bits.Len32(v|1) - 1)
	return uint32(h)<<8 + uint32(frac[(uint64(v)<<8>>h)&255])
}

// cost returns the size in 1/256 bit of the symbols counted by count when coded
// with the distribution of e, as the encoder estimates it, and whether e can
// code them all.
func (e *EncodingTable) cost(count []uint32) (uint64, bool) {
	return cost(&roughLog2, e.norm[:], e.log, count)
}

func cost(frac *[256]uint8, norm []int16, log uint, count []uint32) (uint64, bool) {
	var total uint64
	for s, c := range count {
		if c == 0 {
			continue
		}
		if s >= len(norm) || norm[s] == 0 {
			return 0, false
		}
		p := norm[s]
		total += uint64(c) * uint64(uint32(log)<<8-logBy(frac, uint32(max(p, -p))))
	}
	return total, true
}

// normalize scales the counts of symbols, of which at least two are present, to
// probabilities that sum to 1<<log.
func normalize(norm []int16, count []uint32, total uint32, log uint) {
	size := 1 << log
	sum := 0
	for s, c := range count {
		var p int
		switch {
		case c == 0:
		case uint64(c)<<log < uint64(total):
			p = -1 // "less than 1"
		default:
			p = int((uint64(c)<<log + uint64(total)/2) / uint64(total))
		}
		norm[s] = int16(p)
		sum += max(p, -p)
	}
	// Move the difference one point at a time to where it matters least: the
	// symbol with the smallest or largest count per point.
	for ; sum > size; sum-- {
		best := -1
		for s, p := range norm[:len(count)] {
			if p > 1 && (best < 0 || uint64(count[s])*uint64(2*norm[best]-1) < uint64(count[best])*uint64(2*p-1)) {
				best = s
			}
		}
		norm[best]--
	}
	for ; sum < size; sum++ {
		best := -1
		for s, p := range norm[:len(count)] {
			if p != 0 && (best < 0 || uint64(count[s])*uint64(2*max(norm[best], 1)+1) > uint64(count[best])*uint64(2*max(p, 1)+1)) {
				best = s
			}
		}
		if norm[best] == -1 {
			norm[best] = 1 // it already counted as 1
		}
		norm[best]++
	}
}

// tableLog picks the accuracy log for total symbols of which distinct values
// differ, the highest being the alphabet's limit maxLog.
func tableLog(total, distinct int, maxLog uint) uint {
	log := min(max(bits.Len(uint(total-1))-2, bits.Len(uint(distinct-1))+1, 5), int(maxLog))
	return uint(log)
}

// appendNorm writes the FSE table description of norm (RFC 8878 4.1.1), whose
// probabilities sum to 1<<log.
func appendNorm(dst []byte, norm []int16, log uint) []byte {
	w := bitWriter{out: dst}
	w.add(uint32(log-5), 4)
	remaining := 1 << log
	for s := 0; remaining > 0; {
		p := int(norm[s])
		s++
		limit := remaining + 1
		nb := uint(bits.Len(uint(limit)))
		low := 1<<nb - (limit + 1)
		half := 1 << (nb - 1)
		switch v := p + 1; {
		case v < low:
			w.add(uint32(v), nb-1)
		case v < half:
			w.add(uint32(v), nb)
		default:
			w.add(uint32(v+low), nb)
		}
		remaining -= max(p, -p)
		if p == 0 {
			run := 0
			for norm[s] == 0 {
				s++
				run++
			}
			for ; run >= 3; run -= 3 {
				w.add(3, 2)
			}
			w.add(uint32(run), 2)
		}
	}
	return w.finish()
}

// Build makes the encoding table of a normalized distribution, as Table.Build
// takes it.
func (e *EncodingTable) Build(counts []int16, accuracy int) error {
	if err := checkCounts(counts, accuracy); err != nil {
		e.log = 0
		clear(e.norm[:])
		return err
	}
	e.build(counts, uint(accuracy))
	return nil
}

// Cost returns what coding symbols as often as histogram counts them takes, in
// 1/256 bit, and reports false if one of them has no state.
func (e *EncodingTable) Cost(histogram []uint32) (uint64, bool) {
	return cost(&fracLog2, e.norm[:], e.log, histogram)
}

// BitCount returns the exact length in bits of symbols coded with e, the last
// state included. It returns an error for a symbol with no state.
func (e *EncodingTable) BitCount(symbols []byte) (int, error) {
	for _, s := range symbols {
		if e.norm[s] == 0 {
			return 0, errors.New("zstdcore: a symbol without a state in the table")
		}
	}
	if len(symbols) == 0 {
		return 0, nil
	}
	// Encoding goes from the last symbol, whose state costs nothing, to the
	// first, whose state is written whole.
	total := int(e.log)
	state := uint32(e.symbol[symbols[len(symbols)-1]].first)
	for i := len(symbols) - 2; i >= 0; i-- {
		t := &e.symbol[symbols[i]]
		n := uint((state + t.deltaBits) >> 16)
		total += int(n)
		state = uint32(e.states[int32(state>>(n&31))+t.deltaFind])
	}
	return total, nil
}

// Cost is EncodingTable.Cost for a distribution no table has been built for.
func Cost(counts []int16, accuracy int, histogram []uint32) (uint64, bool) {
	if checkCounts(counts, accuracy) != nil {
		return 0, false
	}
	return cost(&fracLog2, counts, uint(accuracy), histogram)
}

// Normalize scales histogram, the number of times each of up to 256 symbols
// occurs, to a distribution for a table of 1<<accuracy states, in counts, which
// must be at least as long and is cleared beyond it. At least two symbols must
// occur, and no more than there are states; the counts add up to less than
// 1<<32. Every symbol that occurs gets a probability, -1 meaning less than 1.
func Normalize(counts []int16, histogram []uint32, accuracy int) error {
	var total uint64
	distinct := 0
	for _, c := range histogram {
		total += uint64(c)
		if c != 0 {
			distinct++
		}
	}
	if accuracy < MinAccuracy || accuracy > MaxAccuracy || len(histogram) > 256 || len(counts) < len(histogram) ||
		distinct < 2 || distinct > 1<<accuracy || total > 1<<32-1 {
		return errors.New("zstdcore: a histogram or accuracy log that no distribution can be made of")
	}
	clear(counts)
	normalize(counts, histogram, uint32(total), uint(accuracy))
	return nil
}

// AccuracyFor returns the accuracy log to use, at most maxAccuracy, for samples
// symbols from an alphabet of symbols 0 to maxSymbol.
func AccuracyFor(maxAccuracy, samples, maxSymbol int) int {
	maxAccuracy = max(MinAccuracy, min(maxAccuracy, MaxAccuracy))
	return int(tableLog(max(samples, 2), max(0, min(maxSymbol, 255))+1, uint(maxAccuracy)))
}

// AppendDescription appends the description of a normalized distribution, as
// Table.ReadDescription reads it.
func AppendDescription(dst []byte, counts []int16, accuracy int) ([]byte, error) {
	if err := checkCounts(counts, accuracy); err != nil {
		return dst, err
	}
	return appendNorm(dst, counts, uint(accuracy)), nil
}
