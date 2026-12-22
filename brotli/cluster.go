package brotli

import (
	"math"
	"slices"
)

// cluster groups similar histograms so that each group can share one prefix
// code. It returns the group of each histogram and the sum of each group, at
// most limit of them.
func cluster(hists [][]uint32, limit int) (of []int, groups [][]uint32) {
	size := len(hists[0])
	totals := make([]uint64, len(hists))
	order := make([]int, 0, len(hists))
	for i, h := range hists {
		for _, c := range h {
			totals[i] += uint64(c)
		}
		if totals[i] > 0 {
			order = append(order, i)
		}
	}
	of = make([]int, len(hists))
	if len(order) == 0 {
		return of, [][]uint32{make([]uint32, size)}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if totals[a] > totals[b] {
			return -1
		} else if totals[a] < totals[b] {
			return 1
		}
		return 0
	})
	sum := make([]uint32, size)
	joined := func(a, b []uint32) int64 {
		for i := range sum {
			sum[i] = a[i] + b[i]
		}
		return histogramBits(sum)
	}
	add := func(a, b []uint32) {
		for i := range a {
			a[i] += b[i]
		}
	}

	// First join each histogram, the largest first, to the group it costs
	// least to add to, or start a group.
	const groupsAtFirst = 64
	var cost []int64
	for _, i := range order {
		h := hists[i]
		alone := histogramBits(h)
		best, bestDelta := -1, int64(math.MaxInt64)
		for g := range groups {
			if d := joined(groups[g], h) - cost[g]; d < bestDelta {
				best, bestDelta = g, d
			}
		}
		if best < 0 || bestDelta > alone && len(groups) < groupsAtFirst {
			groups = append(groups, slices.Clone(h))
			cost = append(cost, alone)
		} else {
			add(groups[best], h)
			cost[best] += bestDelta
		}
	}

	// Then merge the best pair while that saves bits, or there are too many.
	n := len(groups)
	delta := make([]int64, n*n)
	pair := func(a, b int) { delta[a*n+b] = joined(groups[a], groups[b]) - cost[a] - cost[b] }
	for a := range n {
		for b := a + 1; b < n; b++ {
			pair(a, b)
		}
	}
	for live := n; live > 1; live-- {
		x, y, best := -1, -1, int64(math.MaxInt64)
		for a := range n {
			for b := a + 1; b < n; b++ {
				if groups[a] != nil && groups[b] != nil && delta[a*n+b] < best {
					x, y, best = a, b, delta[a*n+b]
				}
			}
		}
		if best >= 0 && live <= limit {
			break
		}
		add(groups[x], groups[y])
		cost[x] += cost[y] + best
		groups[y] = nil
		for b := range n {
			if b != x && groups[b] != nil {
				pair(min(x, b), max(x, b))
			}
		}
	}
	groups = slices.DeleteFunc(groups, func(g []uint32) bool { return g == nil })

	// Finally give each histogram to the group that codes it best.
	prices := make([][]uint32, len(groups))
	for g := range groups {
		prices[g] = make([]uint32, size)
		symbolCosts(prices[g], groups[g])
	}
	used := make([]int, len(groups)) // new number plus one
	var final [][]uint32
	for i, h := range hists {
		if totals[i] == 0 {
			continue
		}
		best, bestCost := 0, uint64(math.MaxUint64)
		for g := range groups {
			var c uint64
			for s, v := range h {
				c += uint64(v) * uint64(prices[g][s])
			}
			if c < bestCost {
				best, bestCost = g, c
			}
		}
		if used[best] == 0 {
			final = append(final, make([]uint32, size))
			used[best] = len(final)
		}
		of[i] = used[best] - 1
		add(final[of[i]], h)
	}
	// An empty histogram takes the group before it, which keeps the runs of a
	// context map long.
	for i := 1; i < len(of); i++ {
		if totals[i] == 0 {
			of[i] = of[i-1]
		}
	}
	return of, final
}

// blockSplit cuts the symbols of one category into blocks of up to 256 types,
// numbered in the order they first appear.
type blockSplit struct {
	n       int // block types
	types   []uint8
	lengths []int
}

func oneBlock(length int) blockSplit {
	return blockSplit{n: 1, types: []uint8{0}, lengths: []int{length}}
}

// splitBlocks chooses block boundaries at multiples of segment symbols and a
// type, out of at most maxTypes, for every block.
func splitBlocks(symbols []uint16, alphabet, segment, maxTypes int) blockSplit {
	whole := oneBlock(len(symbols))
	segment = max(segment, len(symbols)/256)
	count := len(symbols) / segment // the last segment takes the rest
	if count < 2 {
		return whole
	}
	part := func(i int) []uint16 {
		if i == count-1 {
			return symbols[i*segment:]
		}
		return symbols[i*segment : (i+1)*segment]
	}
	hists := make([][]uint32, count)
	store := make([]uint32, count*alphabet)
	for i := range hists {
		hists[i] = store[i*alphabet : (i+1)*alphabet]
		for _, s := range part(i) {
			hists[i][s]++
		}
	}
	of, groups := cluster(hists, maxTypes)

	// Reassign segments, charging each change of type, and rebuild the types.
	const switchCost = 16 * costOne
	for range 3 {
		k := len(groups)
		if k < 2 {
			return whole
		}
		prices := make([][]uint32, k)
		for g := range groups {
			prices[g] = make([]uint32, alphabet)
			symbolCosts(prices[g], groups[g])
		}
		from := make([]uint8, count*k)
		total := make([]uint64, k)
		for i := range count {
			best := 0
			for g := range k {
				if total[g] < total[best] {
					best = g
				}
			}
			floor := total[best]
			for g := range k {
				from[i*k+g] = uint8(g)
				if i > 0 && floor+switchCost < total[g] {
					total[g] = floor + switchCost
					from[i*k+g] = uint8(best)
				}
				for _, s := range part(i) {
					total[g] += uint64(prices[g][s])
				}
			}
		}
		g := 0
		for j := range k {
			if total[j] < total[g] {
				g = j
			}
		}
		for i := count - 1; i >= 0; i-- {
			of[i] = g
			g = int(from[i*k+g])
		}
		// Number the types still used in order of appearance.
		number := make([]int, k)
		groups = groups[:0]
		for i, g := range of {
			if number[g] == 0 {
				groups = append(groups, make([]uint32, alphabet))
				number[g] = len(groups)
			}
			of[i] = number[g] - 1
			for s, v := range hists[i] {
				groups[of[i]][s] += v
			}
		}
	}
	if len(groups) < 2 {
		return whole
	}

	split := blockSplit{n: len(groups)}
	for i, g := range of {
		if n := len(split.types); n > 0 && int(split.types[n-1]) == g {
			split.lengths[n-1] += len(part(i))
			continue
		}
		split.types = append(split.types, uint8(g))
		split.lengths = append(split.lengths, len(part(i)))
	}
	// Keep the split only if it pays for its own description.
	all := make([]uint32, alphabet)
	cost := int64(len(split.types)*16+40) * costOne
	for _, h := range groups {
		cost += histogramBits(h)
		for s, v := range h {
			all[s] += v
		}
	}
	if cost >= histogramBits(all) {
		return whole
	}
	return split
}
