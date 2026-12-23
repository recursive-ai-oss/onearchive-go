package lz4

import (
	"encoding/binary"
	"math/bits"
	"slices"
	"sync"
)

const (
	minMatch  = 4
	maxOffset = 65535
	// windowSize is the history a linked block or a dictionary may provide.
	windowSize = 65536
	// minBlock is the shortest input that can hold a match.
	minBlock = 13
	// maxBlockInput keeps table positions inside 32 bits.
	maxBlockInput = 0x7E000000

	fastLog = 14
	// skipLog sets how soon the fast finder hurries over data without
	// matches.
	skipLog = 4
	hashLog = 16
)

// compressor finds matches and writes blocks. Its tables hold positions as
// base plus the index in the window being compressed, so that starting an
// unrelated window only moves base past every older entry: an entry further
// back than the current index is never used. A reused compressor therefore
// writes the same bytes as a new one.
type compressor struct {
	level  int
	base   uint32
	next   uint32 // chain levels: the first position not yet in the chains
	extent int    // length of the last window
	slid   int    // bytes discarded from the window since the history began

	fast   []uint32 // 1<<(64-shift) entries
	shift  uint8    // of the five byte hash
	stride int      // also index every stride-th position inside a match; 0: none

	head  *[1 << hashLog]uint32
	chain *[1 << 16]uint16
	plan  *[optimalSpan + 8]step
	path  []step
	spill []byte // a block made aside, see frameEncoder.block
}

// kind groups levels that share tables: fast, chain, optimal.
func kind(level int) int {
	switch {
	case level < 2:
		return 0
	case level < 10:
		return 1
	}
	return 2
}

var compressors [3]sync.Pool

// getCompressor returns a compressor for a valid level, with no history.
func getCompressor(level int) *compressor {
	k := kind(level)
	c, _ := compressors[k].Get().(*compressor)
	if c == nil {
		c = &compressor{base: windowSize}
		if k == 0 {
			c.fast, c.shift = make([]uint32, 1<<fastLog), 64-fastLog
		} else {
			c.head = new([1 << hashLog]uint32)
			c.chain = new([1 << 16]uint16)
			if k == 2 {
				c.plan = new([optimalSpan + 8]step)
			}
		}
	}
	c.level = level
	return c
}

func putCompressor(c *compressor) { compressors[kind(c.level)].Put(c) }

// reset drops all history.
func (c *compressor) reset() {
	advance := uint64(c.base) + uint64(c.extent) + windowSize
	if advance > 1<<30 {
		c.clear()
		advance = windowSize
	}
	c.base, c.next, c.extent, c.slid = uint32(advance), uint32(advance), 0, 0
}

func (c *compressor) clear() {
	if c.fast != nil {
		clear(c.fast)
	} else {
		clear(c.head[:])
		clear(c.chain[:])
	}
}

// slide records that the first n bytes of the window have been discarded.
func (c *compressor) slide(n int) {
	if c.slid += n; c.slid > 1<<30 {
		// The history is forgotten, at a point that depends only on the input
		// and never on the tables' earlier use, which costs a little size once
		// per gigabyte.
		c.clear()
		c.base, c.next, c.slid = windowSize, windowSize, 0
		return
	}
	c.base += uint32(n)
}

// compress appends to dst the block for win[start:]; win[:start] is history
// that has already been seen or loaded from a dictionary.
func (c *compressor) compress(dst, win []byte, start int) []byte {
	c.extent = len(win)
	anchor := start
	if len(win)-start >= minBlock {
		switch kind(c.level) {
		case 0:
			dst, anchor = c.compressFast(dst, win, start)
		case 1:
			dst, anchor = c.compressChain(dst, win, start)
		default:
			dst, anchor = c.compressOptimal(dst, win, start)
		}
	}
	return appendLastLiterals(dst, win[anchor:])
}

// putLength writes the bytes that follow a token for a length of n beyond 15
// at out[at:] and returns the index after them.
func putLength(out []byte, at, n int) int {
	for ; n >= 255; n -= 255 {
		out[at] = 255
		at++
	}
	out[at] = byte(n)
	return at + 1
}

// growOutput returns out with room for need more bytes, as long as its
// capacity.
func growOutput(out []byte, need int) []byte {
	out = slices.Grow(out, need)
	return out[:cap(out)]
}

func appendLength(dst []byte, n int) []byte {
	for ; n >= 255; n -= 255 {
		dst = append(dst, 255)
	}
	return append(dst, byte(n))
}

func appendSequence(dst, literals []byte, offset, length int) []byte {
	ll, ml := len(literals), length-minMatch
	dst = append(dst, byte(min(ll, 15)<<4|min(ml, 15)))
	if ll >= 15 {
		dst = appendLength(dst, ll-15)
	}
	dst = append(dst, literals...)
	dst = append(dst, byte(offset), byte(offset>>8))
	if ml >= 15 {
		dst = appendLength(dst, ml-15)
	}
	return dst
}

func appendLastLiterals(dst, literals []byte) []byte {
	ll := len(literals)
	dst = append(dst, byte(min(ll, 15)<<4))
	if ll >= 15 {
		dst = appendLength(dst, ll-15)
	}
	return append(dst, literals...)
}

// count returns how many bytes from a match those from b, with a before limit
// and b < a.
func count(win []byte, a, b, limit int) int {
	start := a
	for a+8 <= limit {
		if x := binary.LittleEndian.Uint64(win[a:]) ^ binary.LittleEndian.Uint64(win[b:]); x != 0 {
			return a - start + bits.TrailingZeros64(x)>>3
		}
		a += 8
		b += 8
	}
	for a < limit && win[a] == win[b] {
		a++
		b++
	}
	return a - start
}

func hashFast(v uint64, shift uint8) uint32 {
	// A multiplicative hash of the low five bytes.
	return uint32(((v << 24) * 889523592379) >> (shift & 63))
}

func (c *compressor) compressFast(dst, win []byte, i int) ([]byte, int) {
	accel := 1
	if c.level < 0 {
		accel = 1 - c.level
	}
	table, shift, base, stride := c.fast, c.shift, c.base, c.stride
	mask := uint32(len(table) - 1)
	// The block is written by index into out, whose length is the capacity of
	// dst; out[:at] is the output so far.
	at, out := len(dst), dst[:cap(dst)]
	anchor := i
	lastStart, matchEnd := len(win)-matchMargin, len(win)-lastLiterals
	for {
		var offset int
		// The step grows by one for every 1<<skipLog positions without a
		// match. Two positions, i and the one a step on, j, are hashed and
		// looked up together, so that their memory reads overlap. They are
		// decided in order, as if one after the other: j sees the entry of i
		// where the two share one, and is not entered if i matches.
		for tries := accel << skipLog; ; tries++ {
			if i > lastStart {
				return out[:at], anchor
			}
			j := i + tries>>skipLog
			if j > lastStart {
				// Only the position at i is left.
				v := binary.LittleEndian.Uint64(win[i:])
				h := hashFast(v, shift) & mask
				cur := base + uint32(i)
				e := table[h]
				table[h] = cur
				if d := cur - e; d-1 < uint32(min(i, maxOffset)) && binary.LittleEndian.Uint32(win[i-int(d):]) == uint32(v) {
					offset = int(d)
					break
				}
				return out[:at], anchor
			}
			v, w := binary.LittleEndian.Uint64(win[i:]), binary.LittleEndian.Uint64(win[j:])
			h, k := hashFast(v, shift)&mask, hashFast(w, shift)&mask
			cur, next := base+uint32(i), base+uint32(j)
			e, f := table[h], table[k]
			table[h] = cur
			if d := cur - e; d-1 < uint32(min(i, maxOffset)) && binary.LittleEndian.Uint32(win[i-int(d):]) == uint32(v) {
				offset = int(d)
				break
			}
			if k == h {
				f = cur
			}
			table[k] = next
			if d := next - f; d-1 < uint32(min(j, maxOffset)) && binary.LittleEndian.Uint32(win[j-int(d):]) == uint32(w) {
				i, offset = j, int(d)
				break
			}
			tries++
			i = j + tries>>skipLog
		}
		m := i - offset
		for i > anchor && m > 0 && win[i-1] == win[m-1] {
			i--
			m--
		}
		length := minMatch + count(win, i+minMatch, m+minMatch, matchEnd)

		// The sequence: a token, literals, the offset and the length bytes.
		literals, ml := i-anchor, length-minMatch
		if literals+literals>>7+ml>>7+24 > len(out)-at {
			if need := SequenceSize(literals, length); need > len(out)-at {
				out = growOutput(out[:at], need)
			}
		}
		out[at] = byte(min(literals, 15)<<4 | min(ml, 15))
		at++
		// Short literals are copied as 16 bytes, but only where the rest of
		// the block is bound to cover what that writes beyond them: 4 KiB of
		// input makes at least 16 bytes of it.
		if literals < 15 && i+length <= len(win)-4096 && len(out)-at >= 16 {
			*(*[16]byte)(out[at:]) = *(*[16]byte)(win[anchor:])
		} else {
			if literals >= 15 {
				at = putLength(out, at, literals-15)
			}
			copy(out[at:], win[anchor:i])
		}
		at += literals
		binary.LittleEndian.PutUint16(out[at:], uint16(offset))
		at += 2
		if ml >= 15 {
			at = putLength(out, at, ml-15)
		}
		if stride > 0 {
			// Up to the position two before the end, which is indexed anyway.
			for p, end := i, min(i+length-2, lastStart+1); stride < end-p; {
				p += stride
				table[hashFast(binary.LittleEndian.Uint64(win[p:]), shift)&mask] = base + uint32(p)
			}
		}
		i += length
		anchor = i
		if i > lastStart {
			return out[:at], anchor
		}
		table[hashFast(binary.LittleEndian.Uint64(win[i-2:]), shift)&mask] = base + uint32(i-2)
	}
}

// loadDictionary makes c's tables those of the dictionary at the start of a
// window, replacing all history.
func (c *compressor) loadDictionary(d *Dictionary) {
	s := d.index(kind(c.level) == 0)
	if c.fast != nil {
		copy(c.fast, s.fast)
	} else {
		*c.head = *s.head
		*c.chain = *s.chain
	}
	c.base, c.next, c.extent, c.slid = windowSize, s.next, len(d.data), 0
}

// index builds the tables of a dictionary.
func (c *compressor) index(data []byte) {
	if c.fast != nil {
		for i := 0; i+8 <= len(data); i++ {
			c.fast[hashFast(binary.LittleEndian.Uint64(data[i:]), c.shift)&uint32(len(c.fast)-1)] = c.base + uint32(i)
		}
		return
	}
	c.insert(data, len(data)-minMatch+1)
}
