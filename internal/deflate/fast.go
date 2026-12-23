package deflate

// The parsers of levels 1 and 2. They keep the newest position per hash and no
// chains: an entry of a table is base+i+1 for position i of the buffer, so
// entries at or below base are stale or empty.

import (
	"encoding/binary"
	"math/bits"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

// Level 1's table is small enough to stay in the first level of cache, which
// buys more speed than the matches it forgets would save. Level 2 has two of
// the full size.
const quickBits = 13

type (
	quickTable = [1 << quickBits]int32
	hashTable  = [1 << hashBits]int32
)

// Hashes of the low six or four bytes of v, by multiplication.
const hashPrime = 0x9E3779B97F4A7C15

func quickHash(v uint64) uint32 { return uint32((v << 16) * hashPrime >> (64 - quickBits)) }
func hash6(v uint64) uint32     { return uint32((v << 16) * hashPrime >> (64 - hashBits)) }
func hash4(v uint64) uint32     { return uint32((v << 32) * hashPrime >> (64 - hashBits)) }

const (
	quickMask = 1<<quickBits - 1
	hashMask  = 1<<hashBits - 1
)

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
	tab := (*quickTable)(e.fast)
	base := e.base
	if !e.primed {
		for i := 0; i < start && i+8 <= len(in); i++ {
			tab[quickHash(load64(in, i))&quickMask] = base + int32(i) + 1
		}
	}
	end := len(in)
	lit, i := start, start
	for i+9 <= end {
		cv := load64(in, i)
		h := quickHash(cv) & quickMask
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
			// The position after, before stepping on. Seven bytes of it are
			// left in cv, enough to hash.
			cv >>= 8
			h = quickHash(cv) & quickMask
			c = int(tab[h] - base - 1)
			tab[h] = base + int32(i) + 2
			if uint(c) <= uint(i) && i+1-c <= windowSize {
				v := load64(in, c)
				if ok = uint32(v) == uint32(cv); ok {
					i++
					x = v ^ load64(in, i)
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
			tab[quickHash(load64(in, i-1))&quickMask] = base + int32(i-1) + 1
		}
	}
	e.tail(in, max(i, e.bw.pos), tab[:], 16)
}

// index puts a position, whose next bytes are v, into both tables of level 2.
func index(long, short *hashTable, v uint64, entry int32) {
	long[hash6(v)&hashMask] = entry
	short[hash4(v)&hashMask] = entry
}

// double is level 2: the newest position per hash of six bytes, and per hash of
// four.
func (e *encoder) double(in []byte, start int) {
	lt := (*hashTable)(e.long)
	st := (*hashTable)(e.fast)
	base := e.base
	if !e.primed {
		for p := 0; p < start && p+8 <= len(in); p++ {
			index(lt, st, load64(in, p), base+int32(p)+1)
		}
	}
	end := len(in)
	lit, i := start, start
	for i+9 <= end {
		cv := load64(in, i)
		hl, hs := hash6(cv)&hashMask, hash4(cv)&hashMask
		c, s := int(lt[hl]-base-1), int(st[hs]-base-1)
		en := base + int32(i) + 1
		lt[hl], st[hs] = en, en
		n, at := 0, i
		if uint(c) < uint(i) && i-c <= windowSize {
			if x := load64(in, c) ^ cv; uint32(x) == 0 {
				n = matched(in, c, i, x)
			}
		}
		if n < 8 && uint(s) < uint(i) && i-s <= windowSize {
			if x := load64(in, s) ^ cv; uint32(x) == 0 {
				if m := matched(in, s, i, x); m > n {
					n, c = m, s
				}
				// The position after may begin a longer one.
				p := i + 1
				v := load64(in, p)
				q := int(lt[hash6(v)&hashMask] - base - 1)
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
			i += step((i-lit)>>5, byte(hs))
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
		// every other one between into the long one. A hash reads six bytes
		// at most, so one load serves two positions up to two apart.
		stop := min(i, end-7)
		if from+1 < stop {
			v := load64(in, from)
			index(lt, st, v, base+int32(from)+1)
			index(lt, st, v>>8, base+int32(from)+2)
		} else if from < stop {
			index(lt, st, load64(in, from), base+int32(from)+1)
		}
		if p := max(from+2, i-2); p+1 < stop {
			v := load64(in, p)
			index(lt, st, v, base+int32(p)+1)
			index(lt, st, v>>8, base+int32(p)+2)
		} else if p < stop {
			index(lt, st, load64(in, p), base+int32(p)+1)
		}
		p, mid := from+2, min(i-2, stop)
		for ; p+2 < mid; p += 4 {
			v := load64(in, p)
			lt[hash6(v)&hashMask] = base + int32(p) + 1
			lt[hash6(v>>16)&hashMask] = base + int32(p) + 3
		}
		if p < mid {
			lt[hash6(load64(in, p))&hashMask] = base + int32(p) + 1
		}
	}
	e.tail(in, max(i, e.bw.pos), st[:], 32)
}

// tail matches the last positions of a segment, where there are not eight bytes
// to load: the hash takes zeros for those past the end. tab is one of the
// tables, and drop the bits of a load that its hash leaves out: 16 for six bytes,
// 32 for four.
func (e *encoder) tail(in []byte, i int, tab []int32, drop int) {
	base := e.base
	shift := 64 - bits.Len(uint(len(tab)-1))
	for i+4 <= len(in) {
		var b [8]byte
		copy(b[:], in[i:])
		v := binary.LittleEndian.Uint64(b[:])
		h := (v << drop) * hashPrime >> shift
		c := int(tab[h] - base - 1)
		tab[h] = base + int32(i) + 1
		if uint(c) >= uint(i) || i-c > windowSize || fb.Load32(in, c) != uint32(v) {
			i++
			continue
		}
		l := fb.MatchLen(in, c, i, min(maxMatch, len(in)-i))
		e.bw.sequence(in, i, l, i-c)
		i += l
	}
}
