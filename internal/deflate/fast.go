package deflate

// The parsers of levels 1 and 2. They keep the newest position per hash and no
// chains: an entry of a table is base+i+1 for position i of the buffer, so
// entries at or below base are stale or empty.

import (
	"encoding/binary"
	"math/bits"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

type (
	longTable  = [1 << 16]int32
	shortTable = [1 << hashBits]int32
)

// Hashes of the low six, seven and four bytes of v, by multiplication.
const hashPrime = 0x9E3779B97F4A7C15

func hash6(v uint64) uint32 { return uint32((v << 16) * hashPrime >> (64 - hashBits)) }
func hash7(v uint64) uint16 { return uint16((v << 8) * hashPrime >> 48) }
func hash4(v uint64) uint32 { return uint32((v << 32) * hashPrime >> (64 - hashBits)) }

const shortMask = 1<<hashBits - 1

func load64(b []byte, i int) uint64 { return binary.LittleEndian.Uint64(b[i:]) }

// matched is how long the match of in[c:] with in[i:] is, where x is the
// difference between their first eight bytes and c < i.
func matched(in []byte, c, i int, x uint64) int {
	if x != 0 {
		return bits.TrailingZeros64(x) >> 3
	}
	return 8 + fb.MatchLen(in, c+8, i+8, min(maxMatch-8, len(in)-i-8))
}

// quick is level 1: one candidate per hash of six bytes, taken greedily, two
// positions looked at in a turn, with ever longer steps through data that does
// not repeat.
func (e *encoder) quick(in []byte, start int) {
	tab := (*shortTable)(e.fast)
	base := e.base
	if !e.primed {
		for i := 0; i < start && i+8 <= len(in); i++ {
			tab[hash6(load64(in, i))&shortMask] = base + int32(i) + 1
		}
	}
	end := len(in)
	lit, i := start, start
	for i+9 <= end {
		cv := load64(in, i)
		h := hash6(cv) & shortMask
		c := int(tab[h] - base - 1)
		tab[h] = base + int32(i) + 1
		// One comparison refuses both a stale entry and one not behind.
		var x uint64
		ok := uint(c) < uint(i) && i-c <= windowSize
		if ok {
			x = load64(in, c) ^ cv
			ok = uint32(x) == 0
		}
		if !ok {
			// The position after, before stepping on.
			cv = load64(in, i+1)
			h = hash6(cv) & shortMask
			c = int(tab[h] - base - 1)
			tab[h] = base + int32(i) + 2
			if uint(c) <= uint(i) && i+1-c <= windowSize {
				x = load64(in, c) ^ cv
				if ok = uint32(x) == 0; ok {
					i++
				}
			}
		}
		if !ok {
			i += 1 + step((i-lit)>>4, byte(h))
			if i-e.bw.pos >= checkItems {
				e.bw.literals(in, min(i, end))
			}
			continue
		}
		n := matched(in, c, i, x)
		// Back over bytes not yet given to the block.
		for i > e.bw.pos && c > 0 && in[i-1] == in[c-1] {
			i, c, n = i-1, c-1, n+1
		}
		n = min(n, maxMatch)
		e.bw.sequence(in, i, n, i-c)
		i += n
		lit = i
		if i+7 <= end {
			tab[hash6(load64(in, i-1))&shortMask] = base + int32(i-1) + 1
		}
	}
	e.tail(in, max(i, e.bw.pos), e.fast, 6)
}

// double is level 2: the newest position per hash of seven bytes, and per hash
// of four.
func (e *encoder) double(in []byte, start int) {
	lt := (*longTable)(e.long)
	st := (*shortTable)(e.fast)
	base := e.base
	if !e.primed {
		for p := 0; p < start && p+8 <= len(in); p++ {
			v := load64(in, p)
			lt[hash7(v)] = base + int32(p) + 1
			st[hash4(v)&shortMask] = base + int32(p) + 1
		}
	}
	end := len(in)
	lit, i := start, start
	for i+9 <= end {
		cv := load64(in, i)
		hl, hs := hash7(cv), hash4(cv)&shortMask
		c, s := int(lt[hl]-base-1), int(st[hs]-base-1)
		en := base + int32(i) + 1
		lt[hl], st[hs] = en, en
		n, at := 0, i
		if uint(c) < uint(i) && i-c <= windowSize {
			if x := load64(in, c) ^ cv; uint32(x) == 0 {
				n = matched(in, c, i, x)
			}
		}
		if n < 7 && uint(s) < uint(i) && i-s <= windowSize {
			if x := load64(in, s) ^ cv; uint32(x) == 0 {
				if m := matched(in, s, i, x); m > n {
					n, c = m, s
				}
				// The position after may begin a longer one.
				p := i + 1
				v := load64(in, p)
				q := int(lt[hash7(v)] - base - 1)
				if uint(q) < uint(p) && p-q <= windowSize {
					if x := load64(in, q) ^ v; uint32(x) == 0 {
						if m := matched(in, q, p, x); m > n {
							n, c, at = m, q, p
						}
					}
				}
			}
		}
		if n < 4 {
			i += step((i-lit)>>6, byte(hs))
			if i-e.bw.pos >= checkItems {
				e.bw.literals(in, min(i, end))
			}
			continue
		}
		for at > e.bw.pos && c > 0 && in[at-1] == in[c-1] {
			at, c, n = at-1, c-1, n+1
		}
		n = min(n, maxMatch)
		e.bw.sequence(in, at, n, at-c)
		from := i + 1
		i = at + n
		lit = i
		// The first two and last two positions of a match go into both tables,
		// those between into the long one only.
		stop := min(i, end-7)
		for _, p := range [...]int{from, from + 1, max(from+2, i-2), max(from+3, i-1)} {
			if p < stop {
				v := load64(in, p)
				en := base + int32(p) + 1
				lt[hash7(v)] = en
				st[hash4(v)&shortMask] = en
			}
		}
		for p := from + 2; p < min(i-2, stop); p++ {
			lt[hash7(load64(in, p))] = base + int32(p) + 1
		}
	}
	e.tail(in, max(i, e.bw.pos), e.fast, 4)
}

// tail matches the last positions of a segment, where there are not eight bytes
// to load: the hash takes zeros for those past the end. tab is indexed by the
// hash of n bytes, 4 or 6.
func (e *encoder) tail(in []byte, i int, tab []int32, n int) {
	t := (*shortTable)(tab)
	base := e.base
	for i+4 <= len(in) {
		var b [8]byte
		copy(b[:], in[i:])
		v := binary.LittleEndian.Uint64(b[:])
		h := hash4(v)
		if n == 6 {
			h = hash6(v)
		}
		c := int(t[h&shortMask] - base - 1)
		t[h&shortMask] = base + int32(i) + 1
		if uint(c) >= uint(i) || i-c > windowSize || fb.Load32(in, c) != uint32(v) {
			i++
			continue
		}
		l := fb.MatchLen(in, c, i, min(maxMatch, len(in)-i))
		e.bw.sequence(in, i, l, i-c)
		i += l
	}
}
