package bzip2core

import (
	"errors"
	"slices"
)

// LengthBuilder chooses code lengths from counts, as the codec does.
type LengthBuilder struct{}

// Build sets lengths[i] to the code length of a symbol that occurs freq[i]
// times, none longer than maxBits. Every symbol gets a code, occurring or not,
// and the code is complete. When a Huffman code would be deeper than maxBits
// the counts are halved until it is not.
//
// lengths and freq must be equally long, from 3 to MaxSymbols, and maxBits
// from MinCodeLength to MaxCodeLength. Otherwise Build returns an error and
// leaves lengths alone.
func (b *LengthBuilder) Build(lengths []uint8, freq []uint32, maxBits int) error {
	if len(lengths) != len(freq) || len(freq) < 3 || len(freq) > MaxSymbols {
		return errors.New("bzip2core: lengths and frequencies must be equally long, from 3 to 258")
	}
	if maxBits < MinCodeLength || maxBits > MaxCodeLength {
		return errors.New("bzip2core: the longest code must be from 9 to 20 bits")
	}
	codeLengths(lengths, freq, maxBits)
	return nil
}

// codeLengths is Build without its checks.
func codeLengths(lengths []uint8, freq []uint32, limit int) {
	n := len(lengths)
	var leaf [MaxSymbols]uint64 // weight<<16 | symbol
	for s, f := range freq {
		leaf[s] = uint64(max(f, 1))<<16 | uint64(s)
	}
	leaves := leaf[:n]
	for {
		slices.Sort(leaves)
		// Nodes 0 to n-1 are the leaves in order, the rest the merges, which
		// are made in order of weight.
		var weight [2 * MaxSymbols]uint64
		var parent [2 * MaxSymbols]uint16
		for i, l := range leaves {
			weight[i] = l >> 16
		}
		l, m := 0, n
		for node := n; node < 2*n-1; node++ {
			for range 2 {
				pick := m
				if l < n && (m == node || weight[l] <= weight[m]) {
					pick = l
					l++
				} else {
					m++
				}
				weight[node] += weight[pick]
				parent[pick] = uint16(node)
			}
		}
		var depth [2 * MaxSymbols]uint16
		deepest := uint16(0)
		for i := 2*n - 3; i >= 0; i-- {
			depth[i] = depth[parent[i]] + 1
			deepest = max(deepest, depth[i])
		}
		if int(deepest) <= limit {
			for i, l := range leaves {
				lengths[l&0xffff] = uint8(depth[i])
			}
			return
		}
		for i, l := range leaves {
			leaves[i] = (l>>16+1)/2<<16 | l&0xffff
		}
	}
}
