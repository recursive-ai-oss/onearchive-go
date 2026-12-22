package zstd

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
		nb := log - uint(bits.Len16(x)-1)
		base, extra := k.value(int(s))
		t.t[i] = fseEntry(extra) | fseEntry(nb)<<8 | fseEntry(int(x)<<nb-size)<<16 | fseEntry(base)<<32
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
	pos := 0 // in bits
	peek := func() uint32 {
		var v uint32
		for i, at := 0, pos>>3; i < 4 && at+i < len(in); i++ {
			v |= uint32(in[at+i]) << (8 * i)
		}
		return v >> (pos & 7)
	}
	if len(in) == 0 {
		return 0, 0, 0, corrupt(0, "an FSE table description")
	}
	log = uint(in[0]&15) + 5
	if log > maxLog {
		return 0, 0, 0, corrupt(0, "a smaller FSE accuracy log")
	}
	pos = 4
	remaining := 1 << log
	s := 0
	for remaining > 0 {
		if s >= len(norm) {
			return 0, 0, 0, corrupt(pos>>3, "no more symbols than the alphabet has")
		}
		// Values range over 0..remaining+1; the low ones take a bit less.
		limit := remaining + 1
		nb := bits.Len(uint(limit))
		low := 1<<nb - (limit + 1)
		half := 1 << (nb - 1)
		v := int(peek()) & (1<<nb - 1)
		if v&(half-1) < low {
			v &= half - 1
			pos += nb - 1
		} else {
			if v >= half {
				v -= low
			}
			pos += nb
		}
		p := v - 1
		norm[s] = int16(p)
		s++
		remaining -= max(p, -p)
		if p == 0 {
			for {
				r := int(peek() & 3)
				pos += 2
				if r > len(norm)-s {
					return 0, 0, 0, corrupt(pos>>3, "no more symbols than the alphabet has")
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
		if pos > len(in)*8 {
			return 0, 0, 0, corrupt(len(in), "the rest of an FSE table description")
		}
	}
	clear(norm[s:])
	return log, s, (pos + 7) >> 3, nil
}
