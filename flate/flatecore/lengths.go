package flatecore

import (
	"errors"
	"math"
	"math/bits"
	"slices"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

// LengthBuilder chooses Huffman code lengths. The zero value is ready; keeping
// one saves allocating its working memory.
type LengthBuilder struct {
	// Fast settles for a good code where the length limit forbids the Huffman
	// code, as BlockWriter does, instead of finding the best one.
	Fast bool

	h     huffman
	merge *packageMerge
}

// Build sets lengths[i] to the code length of a symbol that occurs freq[i]
// times, none longer than maxBits, and to 0 for a symbol that does not occur.
// The code is complete (RFC 1951 3.2.7): when fewer than two symbols occur, two
// symbols get one bit each.
//
// lengths and freq must be equally long, from 2 to NumLiteralLength; maxBits
// from 1 to MaxCodeLength, and large enough for the symbols that occur; and the
// frequencies must add up to less than 1<<32. Otherwise Build returns an error
// and leaves lengths alone.
func (b *LengthBuilder) Build(lengths []uint8, freq []uint32, maxBits int) error {
	if len(lengths) != len(freq) || len(freq) < 2 || len(freq) > NumLiteralLength {
		return errors.New("flatecore: lengths and frequencies must be equally long, from 2 to 288")
	}
	if maxBits < 1 || maxBits > MaxCodeLength {
		return errors.New("flatecore: the longest code must be from 1 to 15 bits")
	}
	used, total := 0, uint64(0)
	for _, f := range freq {
		if f > 0 {
			used++
			total += uint64(f)
		}
	}
	if used > 1<<maxBits || total > math.MaxUint32 {
		return errors.New("flatecore: too many symbols, or too many occurrences, for the code")
	}
	if b.h.lengths(freq, maxBits, lengths) && !b.Fast {
		if b.merge == nil {
			b.merge = new(packageMerge)
		}
		b.merge.lengths(b.h.sorted[:used], maxBits, lengths)
	}
	return nil
}

// packageMerge finds the best code under a length limit (Larmore and
// Hirschberg, "A fast algorithm for optimal length-limited Huffman codes",
// 1990).
type packageMerge struct {
	list, next [2 * NumLiteralLength]uint64
	leaf       [MaxCodeLength][2 * NumLiteralLength]bool
}

// lengths gives the symbols of sorted, two or more of them as frequency<<16 and
// symbol in rising order, their code lengths. Each level of the lists holds the
// symbols and the pairs of the level before, cheapest first; a symbol's length
// is the number of times it is among the items the last level's first 2n-2 are
// made of.
func (p *packageMerge) lengths(sorted []uint64, limit int, lens []uint8) {
	n, size := len(sorted), 0
	for level := range limit {
		pairs, i, j := size/2, 0, 0
		for size = 0; i < n || j < pairs; size++ {
			if j == pairs || i < n && sorted[i]>>16 <= p.list[2*j]+p.list[2*j+1] {
				p.next[size], p.leaf[level][size] = sorted[i]>>16, true
				i++
			} else {
				p.next[size], p.leaf[level][size] = p.list[2*j]+p.list[2*j+1], false
				j++
			}
		}
		copy(p.list[:size], p.next[:size])
	}
	for _, v := range sorted {
		lens[v&0xFFFF] = 0
	}
	take := 2*n - 2
	for level := limit - 1; level >= 0 && take > 0; level-- {
		leaves := 0
		for _, leaf := range p.leaf[level][:take] {
			if leaf {
				lens[sorted[leaves]&0xFFFF]++
				leaves++
			}
		}
		take = 2 * (take - leaves)
	}
}

// CanonicalCodes sets codes[i] to the code of symbol i in the canonical code of
// lengths (RFC 1951 3.2.2), or to 0 for a length of 0. A code is given ready to
// write with [BlockWriter.WriteBits]: its least significant bit goes first.
//
// The two slices must be equally long, at most NumLiteralLength, and the
// lengths at most MaxCodeLength and not over-subscribed; otherwise it returns
// an error matching ErrFormat.
func CanonicalCodes(codes []uint16, lengths []uint8) error {
	if len(codes) != len(lengths) || len(lengths) > NumLiteralLength {
		return invalid("equally long codes and lengths, at most 288")
	}
	space := 0
	for _, l := range lengths {
		if l > MaxCodeLength {
			return invalid("code lengths of at most 15")
		}
		if l > 0 {
			space += 1 << (MaxCodeLength - l)
		}
	}
	if space > 1<<MaxCodeLength {
		return invalid("a code that is not over-subscribed")
	}
	var packed [NumLiteralLength]uint32
	pack(lengths, packed[:])
	for i := range codes {
		codes[i] = uint16(packed[i])
	}
	return nil
}

// huffman builds the codes of one block.
type huffman struct {
	sorted [fb.NumLit]uint64
	weight [2 * fb.NumLit]uint32
	parent [2 * fb.NumLit]uint16
	depth  [2 * fb.NumLit]uint16
}

// lengths gives each symbol with a frequency a code length of at most limit, and
// the others none. At least two symbols are coded, so that the code is
// complete. It reports whether the limit cut the Huffman code short; h.sorted
// then holds the symbols by rising frequency.
func (h *huffman) lengths(freq []uint32, limit int, lens []uint8) (limited bool) {
	n := 0
	for s, f := range freq {
		lens[s] = 0
		if f > 0 {
			h.sorted[n] = uint64(f)<<16 | uint64(s)
			n++
		}
	}
	if n < 2 {
		s := 0
		if n == 1 {
			s = int(h.sorted[0] & 0xFFFF)
		}
		lens[s] = 1
		if s == 0 {
			lens[1] = 1
		} else {
			lens[0] = 1
		}
		return false
	}
	slices.Sort(h.sorted[:n])
	// Leaves 0..n-1 in order of weight; merged nodes follow, also in order.
	for i := range n {
		h.weight[i] = uint32(h.sorted[i] >> 16)
	}
	leaf, node := 0, n
	for k := n; k < 2*n-1; k++ {
		var sum uint32
		for range 2 {
			m := node
			if leaf < n && (node >= k || h.weight[leaf] <= h.weight[node]) {
				m = leaf
				leaf++
			} else {
				node++
			}
			sum += h.weight[m]
			h.parent[m] = uint16(k)
		}
		h.weight[k] = sum
	}
	var count [fb.MaxBits + 1]int
	h.depth[2*n-2] = 0
	for k := 2*n - 3; k >= 0; k-- {
		h.depth[k] = h.depth[h.parent[k]] + 1
		if k < n {
			limited = limited || int(h.depth[k]) > limit
			count[min(int(h.depth[k]), limit)]++
		}
	}
	// Clamping may have over-subscribed the code. Each step moves one code of
	// the longest length under a shorter one, which frees one slot.
	total := 0
	for l := 1; l <= limit; l++ {
		total += count[l] << (limit - l)
	}
	for ; total > 1<<limit; total-- {
		count[limit]--
		for l := limit - 1; l > 0; l-- {
			if count[l] > 0 {
				count[l]--
				count[l+1] += 2
				break
			}
		}
	}
	// The rarest symbols get the longest codes.
	i := 0
	for l := limit; l > 0; l-- {
		for range count[l] {
			lens[h.sorted[i]&0xFFFF] = uint8(l)
			i++
		}
	}
	return limited
}

// pack assigns the canonical codes of RFC 1951 3.2.2, bit-reversed for
// writing. Each entry is the code, with its length from bit 16.
func pack(lens []uint8, out []uint32) {
	var count, next [fb.MaxBits + 1]uint32
	for _, l := range lens {
		count[l&fb.MaxBits]++
	}
	count[0] = 0
	c := uint32(0)
	for l := 1; l <= fb.MaxBits; l++ {
		c = (c + count[l-1]) << 1
		next[l] = c
	}
	for s, l := range lens {
		if l == 0 {
			out[s] = 0
			continue
		}
		out[s] = uint32(bits.Reverse16(uint16(next[l&fb.MaxBits]))>>(16-l)) | uint32(l)<<16
		next[l&fb.MaxBits]++
	}
}
