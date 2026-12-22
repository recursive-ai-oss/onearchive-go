package zstdcore

import "math/bits"

// An entry of an FSE decoding table packs everything one state needs: the
// number of extra bits of the symbol's value (bits 0-7), the bits to read for
// the next state (8-15), the baseline of the next state (16-31) and the
// baseline of the value (32-63).
type fseEntry uint64

// seqTable is the decoding table of one of the three sequence alphabets.
type seqTable struct {
	log uint
	t   [1 << maxLLLog]fseEntry
}

// seqKind is what one alphabet of the sequences section needs to be decoded.
type seqKind struct {
	name       string
	maxLog     uint
	maxSymbol  int
	value      func(sym int) (base uint32, extra uint8)
	predefined *seqTable
}

var llKind, ofKind, mlKind seqKind

func init() {
	llKind = seqKind{name: "literals length", maxLog: maxLLLog, maxSymbol: maxLLCode,
		value: func(s int) (uint32, uint8) { return llBase[s], llExtra[s] }}
	ofKind = seqKind{name: "offset", maxLog: maxOFLog, maxSymbol: maxOFCode,
		value: func(s int) (uint32, uint8) { return 1 << s, uint8(s) }}
	mlKind = seqKind{name: "match length", maxLog: maxMLLog, maxSymbol: maxMLCode,
		value: func(s int) (uint32, uint8) { return mlBase[s], mlExtra[s] }}
	for _, p := range []struct {
		k    *seqKind
		norm []int16
		log  uint
	}{{&llKind, llDefault[:], defaultLLLog}, {&ofKind, ofDefault[:], defaultOFLog}, {&mlKind, mlDefault[:], defaultMLLog}} {
		p.k.predefined = new(seqTable)
		p.k.predefined.build(p.k, p.norm, p.log)
	}
}

// spread assigns a symbol to every state of a table (RFC 8878 4.1.1). norm sums
// to 1<<log, a "less than 1" probability counting as 1. next receives each
// symbol's first state number.
func spread(table []uint8, next []uint16, norm []int16) {
	size := len(table)
	high := size - 1
	for s, p := range norm {
		if p == -1 {
			table[high] = uint8(s)
			high--
			next[s] = 1
		} else {
			next[s] = uint16(p)
		}
	}
	step := size>>1 + size>>3 + 3
	mask := size - 1
	pos := 0
	for s, p := range norm {
		for range int(max(p, 0)) {
			table[pos] = uint8(s)
			pos = (pos + step) & mask
			for pos > high {
				pos = (pos + step) & mask
			}
		}
	}
}

// transition returns the bits an FSE decoding state reads to reach the next,
// and the baseline they are added to: x is the state's number among those of
// its symbol, counted from the symbol's probability (RFC 8878 4.1.1).
func transition(x uint16, log uint) (nb uint, base int) {
	nb = log - uint(bits.Len16(x)-1)
	return nb, int(x)<<nb - 1<<log
}

// build fills t from a distribution readNorm accepted or a predefined one.
func (t *seqTable) build(k *seqKind, norm []int16, log uint) {
	var symbols [1 << maxLLLog]uint8
	var next [maxMLCode + 1]uint16
	size := 1 << log
	spread(symbols[:size], next[:], norm)
	t.log = log
	for i, s := range symbols[:size] {
		x := next[s]
		next[s]++
		nb, to := transition(x, log)
		base, extra := k.value(int(s))
		t.t[i] = fseEntry(extra) | fseEntry(nb)<<8 | fseEntry(to)<<16 | fseEntry(base)<<32
	}
}

// single makes t the table of RLE mode, which always yields sym.
func (t *seqTable) single(k *seqKind, sym int) {
	base, extra := k.value(sym)
	t.log = 0
	t.t[0] = fseEntry(extra) | fseEntry(base)<<32
}

// readNorm reads an FSE table description (RFC 8878 4.1.1) from the start of
// in. It fills norm, whose length is the size of the alphabet, and returns the
// accuracy log, the number of symbols described and the bytes used.
func readNorm(in []byte, norm []int16, maxLog uint) (log uint, symbols, used int, err error) {
	br := BitReader{data: in}
	peek := func() uint32 {
		v, _ := br.Peek(32)
		return v
	}
	if len(in) == 0 {
		return 0, 0, 0, corrupt(0, "an FSE table description")
	}
	log = uint(in[0]&15) + 5
	if log > maxLog {
		return 0, 0, 0, corrupt(0, "a smaller FSE accuracy log")
	}
	br.pos = 4
	remaining := 1 << log
	s := 0
	for remaining > 0 {
		if s >= len(norm) {
			return 0, 0, 0, corrupt(br.pos>>3, "no more symbols than the alphabet has")
		}
		// Values range over 0..remaining+1; the low ones take a bit less.
		limit := remaining + 1
		nb := bits.Len(uint(limit))
		low := 1<<nb - (limit + 1)
		half := 1 << (nb - 1)
		v := int(peek()) & (1<<nb - 1)
		if v&(half-1) < low {
			v &= half - 1
			br.pos += nb - 1
		} else {
			if v >= half {
				v -= low
			}
			br.pos += nb
		}
		p := v - 1
		norm[s] = int16(p)
		s++
		remaining -= max(p, -p)
		if p == 0 {
			for {
				r := int(peek() & 3)
				br.pos += 2
				if r > len(norm)-s {
					return 0, 0, 0, corrupt(br.pos>>3, "no more symbols than the alphabet has")
				}
				for range r {
					norm[s] = 0
					s++
				}
				if r != 3 {
					break
				}
			}
		}
		if br.pos > len(in)*8 {
			return 0, 0, 0, corrupt(len(in), "the rest of an FSE table description")
		}
	}
	clear(norm[s:])
	return log, s, (br.pos + 7) >> 3, nil
}

// The accuracy logs an FSE table may have here: the format's least, and the
// largest any alphabet of it allows.
const (
	MinAccuracy = 5
	MaxAccuracy = 9
)

// State is one state of an FSE decoding table: the symbol it yields, then the
// next state is Base plus the next Bits bits.
type State struct {
	Symbol uint8
	Bits   uint8
	Base   uint16
}

// Table is an FSE decoding table over any alphabet of up to 256 symbols. The
// zero Table is empty; Build, BuildRLE and ReadDescription may be called again
// and again, reusing its memory, and leave it empty when they fail.
type Table struct {
	states    []State
	log       uint
	maxSymbol int
}

// checkCounts accepts a normalized distribution: a probability for each symbol,
// -1 meaning less than 1, adding up to 1<<accuracy.
func checkCounts(counts []int16, accuracy int) error {
	if accuracy < MinAccuracy || accuracy > MaxAccuracy || len(counts) > 256 {
		return corrupt(0, "an accuracy log of 5 to 9 and at most 256 symbols")
	}
	sum := 0
	for _, c := range counts {
		if c < -1 {
			return corrupt(0, "probabilities of -1 or more")
		}
		sum += max(int(c), -int(c))
	}
	if sum != 1<<accuracy {
		return corrupt(0, "probabilities that add up to the table size")
	}
	return nil
}

// Build makes the table of a normalized distribution (RFC 8878 4.1.1): counts
// holds the probability of each symbol, -1 meaning less than 1, and they add up
// to 1<<accuracy.
func (t *Table) Build(counts []int16, accuracy int) error {
	t.states = t.states[:0]
	if err := checkCounts(counts, accuracy); err != nil {
		return err
	}
	var symbols [1 << MaxAccuracy]uint8
	var next [256]uint16
	size := 1 << accuracy
	spread(symbols[:size], next[:], counts)
	t.log, t.maxSymbol = uint(accuracy), 0
	for _, s := range symbols[:size] {
		x := next[s]
		next[s]++
		nb, base := transition(x, t.log)
		t.states = append(t.states, State{s, uint8(nb), uint16(base)})
		t.maxSymbol = max(t.maxSymbol, int(s))
	}
	return nil
}

// BuildRLE makes the table of one state, which always yields symbol and reads
// no bits (RFC 8878 3.1.1.3.2.1).
func (t *Table) BuildRLE(symbol int) error {
	t.states = t.states[:0]
	if symbol < 0 || symbol > 255 {
		return corrupt(0, "a symbol of 0 to 255")
	}
	t.states = append(t.states, State{Symbol: uint8(symbol)})
	t.log, t.maxSymbol = 0, symbol
	return nil
}

// ReadDescription builds the table from the description at the start of in (RFC
// 8878 4.1.1) and returns the bytes it takes. A symbol above maxSymbol, at
// most 255, or an accuracy log above maxAccuracy, at most MaxAccuracy, is an
// error matching ErrFormat.
func (t *Table) ReadDescription(in []byte, maxSymbol, maxAccuracy int) (int, error) {
	t.states = t.states[:0]
	var counts [256]int16
	maxSymbol = max(0, min(maxSymbol, 255))
	log, n, used, err := readNorm(in, counts[:maxSymbol+1], uint(max(0, min(maxAccuracy, MaxAccuracy))))
	if err != nil {
		return 0, err
	}
	return used, t.Build(counts[:n], int(log))
}

// Accuracy returns the accuracy log of the table: it has 1<<Accuracy states, 1
// for an RLE table.
func (t *Table) Accuracy() int { return int(t.log) }

// MaxSymbol returns the highest symbol a state yields.
func (t *Table) MaxSymbol() int { return t.maxSymbol }

// States returns the states of the table in order, none if it is empty. The
// slice is valid until the table is built again and must not be changed.
func (t *Table) States() []State { return t.states }
