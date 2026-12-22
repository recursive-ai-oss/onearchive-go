package lz4

import "encoding/binary"

const (
	// enoughMatch ends a search: a longer match is not worth looking for.
	enoughMatch = 256
	// lazyMatch is the length taken without looking one byte further on.
	lazyMatch = 64
)

// depths are the chain candidates examined at a position with no match yet, and
// one and two bytes after a match, by level.
var depths = [MaxLevel + 1][3]int{
	2: {6, 3, 0}, 3: {10, 4, 1}, 4: {24, 9, 2}, 5: {48, 19, 4},
	6: {88, 35, 8}, 7: {136, 54, 13}, 8: {192, 76, 19}, 9: {256, 102, 25},
	10: {56}, 11: {100}, 12: {128},
}

// insert adds every position before end to the hash chains.
func (c *compressor) insert(win []byte, end int) {
	i := 0
	if c.next > c.base {
		i = int(c.next - c.base)
	}
	if i >= end {
		return
	}
	for ; i < end; i++ {
		h := (binary.LittleEndian.Uint32(win[i:]) * 2654435761) >> (32 - hashLog)
		cur := c.base + uint32(i)
		delta := cur - c.head[h&(1<<hashLog-1)]
		if delta > maxOffset {
			delta = 0
		}
		c.chain[cur&0xFFFF] = uint16(delta)
		c.head[h&(1<<hashLog-1)] = cur
	}
	c.next = c.base + uint32(end)
}

// search returns the longest match at i that is longer than best, or a zero
// offset, examining at most attempts candidates, nearest first.
func (c *compressor) search(win []byte, i, best, attempts int) (length, offset int) {
	c.insert(win, i+1)
	matchEnd := len(win) - lastLiterals
	if i+best >= matchEnd {
		return 0, 0
	}
	cur := c.base + uint32(i)
	at := cur
	first := binary.LittleEndian.Uint32(win[i:])
	for ; attempts > 0; attempts-- {
		delta := c.chain[at&0xFFFF]
		if delta == 0 {
			break
		}
		at -= uint32(delta)
		d := int(cur - at)
		if d > min(i, maxOffset) {
			break
		}
		m := i - d
		if win[m+best] == win[i+best] && binary.LittleEndian.Uint32(win[m:]) == first {
			if l := minMatch + count(win, i+minMatch, m+minMatch, matchEnd); l > best {
				best, length, offset = l, l, d
				if l >= enoughMatch || i+l >= matchEnd {
					break
				}
			}
		}
	}
	return length, offset
}

func (c *compressor) compressChain(dst, win []byte, i int) ([]byte, int) {
	depth := &depths[c.level]
	anchor := i
	lastStart := len(win) - matchMargin
	for i <= lastStart {
		length, offset := c.search(win, i, minMatch-1, depth[0])
		if offset == 0 {
			i++
			continue
		}
		// Lazy matching: a longer match starting a byte or two later wins.
		for depth[1] > 0 && length < lazyMatch && i+1 <= lastStart {
			if l, o := c.search(win, i+1, length, depth[1]); o != 0 {
				i, length, offset = i+1, l, o
				continue
			}
			if i+2 <= lastStart {
				if l, o := c.search(win, i+2, length+1, depth[2]); o != 0 {
					i, length, offset = i+2, l, o
					continue
				}
			}
			break
		}
		for i > anchor && i > offset && win[i-1] == win[i-offset-1] {
			i--
			length++
		}
		dst = appendSequence(dst, win[anchor:i], offset, length)
		i += length
		anchor = i
	}
	return dst, anchor
}
