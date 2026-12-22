package lz4

// optimalSpan is how far ahead the optimal parse plans.
const optimalSpan = 4096

// step is the cheapest way found to reach a position of the plan.
type step struct {
	price    int32
	length   int32 // of the last sequence part: 1 for a literal
	offset   int32
	literals int32 // length of the literal run ending here
}

const unreached = 1 << 30

// lengthBytes is the number of extra length bytes for a nibble value n.
func lengthBytes(n int) int32 {
	if n < 15 {
		return 0
	}
	return int32((n-15)/255 + 1)
}

// compressOptimal chooses the literals and matches of a stretch by dynamic
// programming over the bytes of output they cost.
func (c *compressor) compressOptimal(dst, win []byte, i int) ([]byte, int) {
	attempts := depths[c.level][0]
	plan := c.plan
	anchor := i
	lastStart := len(win) - matchMargin
	for i <= lastStart {
		length, offset := c.search(win, i, minMatch-1, attempts)
		if offset == 0 {
			i++
			continue
		}
		for i > anchor && i > offset && win[i-1] == win[i-offset-1] {
			i--
			length++
		}
		if length >= enoughMatch {
			dst = appendSequence(dst, win[anchor:i], offset, length)
			i += length
			anchor = i
			continue
		}

		plan[0] = step{literals: int32(i - anchor)}
		last := 0
		// reach offers every length of a match at p.
		reach := func(p, length, offset int) {
			for ; last < p+length; last++ {
				plan[last+1] = step{price: unreached}
			}
			for k := minMatch; k <= length; k++ {
				price := plan[p].price + 3 + lengthBytes(k-minMatch)
				if price < plan[p+k].price {
					plan[p+k] = step{price: price, length: int32(k), offset: int32(offset)}
				}
			}
		}
		reach(0, length, offset)
		// A match long enough to take as it is ends the plan.
		tail, tailOffset := 0, 0
		for p := 1; p <= last; p++ {
			run := plan[p-1].literals + 1
			price := plan[p-1].price + 1
			// A run costs one more byte at 15 literals and every 255 after.
			if run >= 15 && (run-15)%255 == 0 {
				price++
			}
			if price < plan[p].price {
				plan[p] = step{price: price, length: 1, literals: run}
			}
			if p == last || i+p > lastStart {
				continue
			}
			// Skip positions where a match cannot improve on one starting a
			// byte later.
			if plan[p+1].price <= plan[p].price && (p+minMatch > last || plan[p+minMatch].price >= plan[p].price+3) {
				continue
			}
			l, o := c.search(win, i+p, minMatch-1, attempts)
			if o == 0 {
				continue
			}
			if l >= enoughMatch || p+l >= optimalSpan {
				last, tail, tailOffset = p, l, o
				break
			}
			reach(p, l, o)
		}

		path := c.path[:0]
		for p := last; p > 0; p -= int(plan[p].length) {
			if plan[p].length > 1 {
				s := plan[p]
				s.price = int32(p) - s.length // where the match starts
				path = append(path, s)
			}
		}
		c.path = path
		for k := len(path) - 1; k >= 0; k-- {
			start := i + int(path[k].price)
			dst = appendSequence(dst, win[anchor:start], int(path[k].offset), int(path[k].length))
			anchor = start + int(path[k].length)
		}
		i += last
		if tail > 0 {
			dst = appendSequence(dst, win[anchor:i], tailOffset, tail)
			i += tail
			anchor = i
		}
	}
	return dst, anchor
}
