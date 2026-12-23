package brotli

import (
	"encoding/binary"
	"math/bits"
	"slices"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// The fastest quality has an encoder of its own: one probe a position, one
// block type and one code per category, and symbols chosen as the input is
// parsed, so that the data is read once and the commands once.

const (
	fastHashBytes = 6
	fastHashBits  = 15
	fastSkip      = 5  // misses speed the search up by 1 per 1<<fastSkip literals
	fastMaxBits   = 14 // the longest code, so that four fit in a word
	// The distance alphabet with NPOSTFIX and NDIRECT zero (RFC 7932 4).
	fastDistances = 16 + 48
)

// fastCommand is a command ready to be written.
type fastCommand struct {
	insert uint32
	copy   uint32 // zero in the last command of a block with literals only
	sym    uint16 // insert-and-copy symbol
	dsym   uint8  // distance symbol, or fastNoDistance
	ic, cc uint8  // length codes
	dbits  uint8  // extra bits of the distance
	dextra uint32
}

const fastNoDistance = 0xff

// fastEncoder is the working memory of the fastest quality.
type fastEncoder struct {
	cmds     []fastCommand
	literals [4][256]uint32 // histogram in four parts, which do not wait on each other
	commands [brotlibits.MaxAlphabet]uint32
	dists    [fastDistances]uint32
	codes    [numCategories]brotlibits.Code
}

// add records literals data[from:to] followed by a copy of n bytes at dist.
func (f *fastEncoder) add(data []byte, from, to, n int, dist uint32, ring *distanceRing) {
	f.count(data[from:to])
	// Filled in place: a command built aside and appended is stored twice.
	if len(f.cmds) == cap(f.cmds) {
		f.cmds = slices.Grow(f.cmds, 1)
	}
	f.cmds = f.cmds[:len(f.cmds)+1]
	c := &f.cmds[len(f.cmds)-1]
	insert := uint32(to - from)
	ic, cc := insertCode(insert), copyCode(uint32(n))
	last := dist == ring[0]
	sym := commandSymbol(ic, cc, last)
	f.commands[sym%brotlibits.MaxAlphabet]++
	c.insert, c.copy, c.sym = insert, uint32(n), uint16(sym)
	c.ic, c.cc = uint8(ic), uint8(cc)
	c.dsym, c.dbits, c.dextra = fastNoDistance, 0, 0
	if !last {
		ring.push(dist)
		v := dist + 3
		nbits := bits.Len32(v) - 2
		dsym := 16 + 2*(nbits-1) + int(v>>nbits&1)
		c.dsym, c.dbits, c.dextra = uint8(dsym), uint8(nbits), v&(1<<nbits-1)
		f.dists[dsym%fastDistances]++
	} else if sym >= 128 {
		c.dsym = 0
		f.dists[0]++
	}
}

func (f *fastEncoder) count(p []byte) {
	for ; len(p) >= 4; p = p[4:] {
		f.literals[0][p[0]]++
		f.literals[1][p[1]]++
		f.literals[2][p[2]]++
		f.literals[3][p[3]]++
	}
	for _, b := range p {
		f.literals[0][b]++
	}
}

// parseFast fills e.fast with the commands of data[start:].
func (e *encoder) parseFast(data []byte, start int) {
	f := &e.fast
	f.cmds = f.cmds[:0]
	clear(f.literals[:])
	clear(f.commands[:])
	clear(f.dists[:])

	m := &e.chain
	table := (*[1 << fastHashBits]uint32)(m.head)
	off, base, window := m.off, m.base, e.window
	ring := e.ring
	n := len(data)
	i, literals := start, start
	// Every position looked at has 8 bytes, and so has the one after it.
	limit := n - 9
	for i <= limit {
		v := binary.LittleEndian.Uint64(data[i:])
		h := v << (64 - 8*fastHashBytes) * hashMultiplier8 >> (64 - fastHashBits)
		c := int(int32(table[h] - off))
		table[h] = off + uint32(i)
		at, from := i, c
		// A copy of the last distance one byte on is cheaper than any other.
		if d := int(ring[0]); d <= min(window, base+i) && d <= i+1 && binary.LittleEndian.Uint32(data[i+1-d:]) == uint32(v>>8) {
			at, from = i+1, i+1-d
		} else if c < 0 || c >= i || i-c > min(window, base+i) || binary.LittleEndian.Uint32(data[c:]) != uint32(v) {
			i += skipStep((i-literals)>>fastSkip, byte(h))
			continue
		}
		length := 4 + matchLength(data[from+4:], data[at+4:])
		for at > literals && from > 0 && data[at-1] == data[from-1] {
			at, from, length = at-1, from-1, length+1
		}
		f.add(data, literals, at, length, uint32(at-from), &ring)
		i = at + length
		literals = i
		if i <= limit {
			// Enter the position before the next, which a repeat often shares.
			v := binary.LittleEndian.Uint64(data[i-1:])
			table[v<<(64-8*fastHashBytes)*hashMultiplier8>>(64-fastHashBits)] = off + uint32(i-1)
		}
	}
	e.ring = ring
	if literals < n {
		f.count(data[literals:])
		c := fastCommand{insert: uint32(n - literals), dsym: fastNoDistance}
		ic := insertCode(c.insert)
		c.ic, c.sym = uint8(ic), uint16(commandSymbol(ic, 0, true))
		f.commands[c.sym%brotlibits.MaxAlphabet]++
		f.cmds = append(f.cmds, c)
	}
}

// writeFast writes the meta-block of data[start:] as parseFast left it
// (RFC 7932 9.2).
func (e *encoder) writeFast(data []byte, start int, last bool) {
	f := &e.fast
	w := &e.w
	writeLengthHeader(w, len(data)-start, last)
	if !last {
		w.Put(1, 0) // compressed
	}
	// One block type of each category, NPOSTFIX and NDIRECT zero, context
	// mode LSB6, and one literal and one distance code.
	w.Put(3, 0)
	w.Put(6, 0)
	w.Put(2, 0)
	w.Put(2, 0)

	var lit [256]uint32
	for i := range lit {
		lit[i] = f.literals[0][i] + f.literals[1][i] + f.literals[2][i] + f.literals[3][i]
	}
	hb := &e.blocks.hb
	for k, h := range [numCategories][]uint32{lit[:], f.commands[:], f.dists[:]} {
		limit := brotlibits.MaxCodeLength
		if k == literalCategory {
			limit = fastMaxBits
		}
		hb.WriteCodeLimit(w, h, &f.codes[k], limit)
	}

	// Each literal's code and length, the length in the low byte.
	var codes [256]uint32
	for s, d := range f.codes[literalCategory].Depth[:256] {
		codes[s] = uint32(f.codes[literalCategory].Bits[s])<<8 | uint32(d)
	}
	cmdDepth := (*[brotlibits.MaxAlphabet]uint8)(f.codes[commandCategory].Depth)
	cmdBits := (*[brotlibits.MaxAlphabet]uint16)(f.codes[commandCategory].Bits)
	distDepth := (*[fastDistances]uint8)(f.codes[distanceCategory].Depth)
	distBits := (*[fastDistances]uint16)(f.codes[distanceCategory].Bits)

	// Room for the longest any command and literal can be.
	acc, n := w.Take()
	out := slices.Grow(w.Out, 2*(len(data)-start)+16*len(f.cmds)+64)
	// acc holds n < 8 bits between flushes.
	pos := len(out)
	out = out[:cap(out)]
	flush := func() {
		binary.LittleEndian.PutUint64(out[pos:], acc)
		pos += int(n >> 3)
		acc >>= n & 56
		n &= 7
	}
	put := func(code uint32, k uint8) {
		acc |= uint64(code) << (n & 63)
		n += uint(k)
	}
	flush()
	p := data[start:]
	for i := range f.cmds {
		c := &f.cmds[i]
		s := c.sym % brotlibits.MaxAlphabet
		put(uint32(cmdBits[s]), cmdDepth[s])
		put(c.insert-insertBase[c.ic%24], insertExtra[c.ic%24])
		flush()
		if c.copy != 0 {
			put(c.copy-copyBase[c.cc%24], copyExtra[c.cc%24])
		}
		flush()
		literals := p[:c.insert]
		p = p[int(c.insert)+int(c.copy):]
		for ; len(literals) >= 4; literals = literals[4:] {
			q := (*[4]byte)(literals)
			a, b := codes[q[0]], codes[q[1]]
			put(a>>8, uint8(a))
			put(b>>8, uint8(b))
			a, b = codes[q[2]], codes[q[3]]
			put(a>>8, uint8(a))
			put(b>>8, uint8(b))
			flush()
		}
		for _, v := range literals {
			a := codes[v]
			put(a>>8, uint8(a))
		}
		flush()
		if c.dsym != fastNoDistance {
			s := c.dsym % fastDistances
			put(uint32(distBits[s]), distDepth[s])
			put(c.dextra, c.dbits)
			flush()
		}
	}
	w.Give(out[:pos], acc, n)
}
