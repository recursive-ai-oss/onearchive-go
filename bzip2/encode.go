package bzip2

import "slices"

// The writer's choices where the format leaves them open. None of them changes
// what a reader does; they decide the size of the output.

const (
	// blockMargin is kept free in a block: a block holds level*100000-19
	// symbols of the first stage, as the bzip2 tool's do (measured).
	blockMargin = 19
	// longestRun is the most bytes coded as one run of four and a count. The
	// tool writes no more, though a count byte could say 4 more.
	longestRun = 255
	passes     = 6 // refinements of the code tables
)

// bitWriter appends bits to out, most significant first.
type bitWriter struct {
	out []byte
	acc uint64
	n   uint // bits in acc not yet in out; below 32 between calls
}

// put appends the low k bits of v, which has no others. k is at most 32.
func (w *bitWriter) put(v uint32, k uint) {
	w.acc = w.acc<<k | uint64(v)
	w.n += k
	if w.n >= 32 {
		w.n -= 32
		u := uint32(w.acc >> w.n)
		w.out = append(w.out, byte(u>>24), byte(u>>16), byte(u>>8), byte(u))
	}
}

// bytes moves the whole bytes held back to out.
func (w *bitWriter) bytes() {
	for w.n >= 8 {
		w.n -= 8
		w.out = append(w.out, byte(w.acc>>w.n))
	}
}

// encoder turns input into one stream, collected in bits.out.
type encoder struct {
	maxLength int
	limit     int // first-stage bytes in a block
	bits      bitWriter

	block     []byte // the block being collected, after the first stage
	blockCRC  uint32
	streamCRC uint32
	runByte   byte
	run       int // input bytes of runByte not yet in a block

	sorter  blockSorter
	column  []byte
	symbols []uint16
	groups  []uint8 // the table of each group of symbols

	tables int
	freq   [maxTables][maxSymbols]uint32
	length [maxTables][maxSymbols]uint8
}

// start begins a stream in out, which may already hold other data.
func (e *encoder) start(out []byte, level, maxLength int) {
	e.maxLength = maxLength
	e.limit = level*blockUnit - blockMargin
	e.bits = bitWriter{out: append(out, 'B', 'Z', 'h', byte('0'+level))}
	e.block = e.block[:0]
	e.blockCRC, e.streamCRC, e.run = crcInit, 0, 0
}

// add takes input up to the point where a block is compressed, or all of it,
// and returns how much it took.
func (e *encoder) add(p []byte) (int, bool) {
	i := 0
	for i < len(p) {
		b := p[i]
		if e.run > 0 && b == e.runByte {
			j, end := i+1, min(len(p), i+longestRun-e.run)
			for j < end && p[j] == b {
				j++
			}
			e.run += j - i
			i = j
			if e.run == longestRun && e.commit() {
				return i, true
			}
			continue
		}
		wrote := e.run > 0 && e.commit()
		e.runByte, e.run = b, 1
		i++
		if wrote {
			return i, true
		}
	}
	return i, false
}

// commit moves the pending run into the block: up to three bytes as they are,
// more as four and a count, which stay in one block. It reports whether it
// compressed a block to make room.
func (e *encoder) commit() bool {
	wrote := false
	b, n := e.runByte, e.run
	e.run = 0
	t := &crcTables[0]
	if n < 4 {
		for range n {
			if len(e.block) >= e.limit {
				e.endBlock()
				wrote = true
			}
			e.block = append(e.block, b)
			e.blockCRC = e.blockCRC<<8 ^ t[byte(e.blockCRC>>24)^b]
		}
		return wrote
	}
	if len(e.block)+5 > e.limit {
		e.endBlock()
		wrote = true
	}
	e.block = append(e.block, b, b, b, b, byte(n-4))
	for range n {
		e.blockCRC = e.blockCRC<<8 ^ t[byte(e.blockCRC>>24)^b]
	}
	return wrote
}

// finish ends the stream.
func (e *encoder) finish() {
	if e.run > 0 {
		e.commit()
	}
	if len(e.block) > 0 {
		e.endBlock()
	}
	w := &e.bits
	w.put(endMagic>>24, 24)
	w.put(endMagic&0xffffff, 24)
	w.put(e.streamCRC, 32)
	if r := w.n % 8; r != 0 {
		w.put(0, 8-r)
	}
	w.bytes()
}

// endBlock compresses the collected block.
func (e *encoder) endBlock() {
	n := len(e.block)
	crc := ^e.blockCRC
	e.streamCRC = combineCRC(e.streamCRC, crc)
	e.blockCRC = crcInit

	e.column = slices.Grow(e.column[:0], n)[:n]
	origin := e.sorter.transform(e.column, e.block)

	var inUse [256]bool
	for _, c := range e.block {
		inUse[c] = true
	}
	var rank [256]uint8
	used := 0
	for c, ok := range inUse {
		if ok {
			rank[c] = uint8(used)
			used++
		}
	}
	e.moveToFront(&rank, used)
	e.chooseTables(used + 2)

	w := &e.bits
	w.put(blockMagic>>24, 24)
	w.put(blockMagic&0xffffff, 24)
	w.put(crc, 32)
	w.put(0, 1) // not randomised
	w.put(uint32(origin), 24)

	var rows uint32
	var row [16]uint32
	for c, ok := range inUse {
		if ok {
			rows |= 0x8000 >> (c / 16)
			row[c/16] |= 0x8000 >> (c % 16)
		}
	}
	w.put(rows, 16)
	for _, r := range row {
		if r != 0 {
			w.put(r, 16)
		}
	}

	w.put(uint32(e.tables), 3)
	w.put(uint32(len(e.groups)), 15)
	order := [maxTables]uint8{0, 1, 2, 3, 4, 5}
	for _, t := range e.groups {
		j := 0
		for order[j] != t {
			j++
		}
		copy(order[1:j+1], order[:j])
		order[0] = t
		w.put((1<<j-1)<<1, uint(j+1))
	}

	var codes [maxTables][maxSymbols]uint32 // code<<8 | length
	for t := range e.tables {
		lengths := e.length[t][:used+2]
		current := lengths[0]
		w.put(uint32(current), 5)
		for _, l := range lengths {
			for ; current < l; current++ {
				w.put(0b10, 2)
			}
			for ; current > l; current-- {
				w.put(0b11, 2)
			}
			w.put(0, 1)
		}
		canonical(&codes[t], lengths)
	}

	symbols := e.symbols
	for _, t := range e.groups {
		group := symbols[:min(groupSize, len(symbols))]
		symbols = symbols[len(group):]
		table := &codes[t]
		for _, s := range group {
			c := table[s]
			w.put(c>>8, uint(c&0xff))
		}
	}
	w.bytes()
	e.block = e.block[:0]
}

// canonical assigns the codes a reader derives from the lengths.
func canonical(codes *[maxSymbols]uint32, lengths []uint8) {
	var count, next [maxCodeLen + 1]uint32
	for _, l := range lengths {
		count[l]++
	}
	var code uint32
	for l := 1; l <= maxCodeLen; l++ {
		code = (code + count[l-1]) << 1
		next[l] = code
	}
	for s, l := range lengths {
		codes[s] = next[l]<<8 | uint32(l)
		next[l]++
	}
}

// moveToFront turns e.column into the symbols to code: the place of each byte
// in a list of the bytes by last use, runs of the front place written as their
// length in bijective base 2, and an end symbol.
func (e *encoder) moveToFront(rank *[256]uint8, used int) {
	out := slices.Grow(e.symbols[:0], len(e.column)+1)
	var front [256]uint8
	for i := range front {
		front[i] = uint8(i)
	}
	run := 0
	flush := func() {
		for run > 0 {
			run--
			out = append(out, uint16(run&1))
			run >>= 1
		}
	}
	for _, c := range e.column {
		r := rank[c]
		if front[0] == r {
			run++
			continue
		}
		flush()
		moved := front[0]
		front[0] = r
		j := 1
		for ; j < len(front); j++ {
			t := front[j]
			front[j] = moved
			if t == r {
				break
			}
			moved = t
		}
		out = append(out, uint16(j+1))
	}
	flush()
	e.symbols = append(out, uint16(used+1))
}

// chooseTables picks the code tables and the one each group of symbols uses.
// The groups start dealt to the tables in order, and then each pass gives every
// group the table that codes it shortest and rebuilds the tables from the
// groups they received.
func (e *encoder) chooseTables(alphabet int) {
	symbols := e.symbols
	n := len(symbols)
	tables := 6
	switch {
	case n < 200:
		tables = 2
	case n < 600:
		tables = 3
	case n < 1200:
		tables = 4
	case n < 2400:
		tables = 5
	}
	groups := (n + groupSize - 1) / groupSize
	e.groups = slices.Grow(e.groups[:0], groups)[:groups]
	for g := range e.groups {
		e.groups[g] = uint8(g * tables / groups)
	}
	e.count(tables, alphabet)
	for t := range tables {
		codeLengths(e.length[t][:alphabet], e.freq[t][:alphabet], e.maxLength)
	}

	for range passes {
		// Ten bits for each table hold the cost of a group in all of them.
		var cost [maxSymbols]uint64
		for t := range tables {
			for s, l := range e.length[t][:alphabet] {
				cost[s] += uint64(l) << (10 * t)
			}
		}
		var changed [maxTables]bool
		any := false
		for g := range e.groups {
			group := symbols[g*groupSize : min((g+1)*groupSize, n)]
			var sum uint64
			for _, s := range group {
				sum += cost[s]
			}
			best, bits := 0, sum&1023
			for t := 1; t < tables; t++ {
				if c := sum >> (10 * t) & 1023; c < bits {
					best, bits = t, c
				}
			}
			if old := e.groups[g]; int(old) != best {
				changed[old], changed[best], any = true, true, true
				e.groups[g] = uint8(best)
			}
		}
		if !any {
			break
		}
		e.count(tables, alphabet)
		for t := range tables {
			if changed[t] {
				codeLengths(e.length[t][:alphabet], e.freq[t][:alphabet], e.maxLength)
			}
		}
	}

	// Drop the tables no group uses. The format wants two at least.
	var inUse [maxTables]bool
	for _, t := range e.groups {
		inUse[t] = true
	}
	var number [maxTables]uint8
	kept := 0
	for t := range tables {
		if inUse[t] {
			number[t] = uint8(kept)
			e.length[kept] = e.length[t]
			kept++
		}
	}
	for g, t := range e.groups {
		e.groups[g] = number[t]
	}
	if kept == 1 {
		e.length[1] = e.length[0]
		kept = 2
	}
	e.tables = kept
}

// count tallies the symbols of the groups of each table.
func (e *encoder) count(tables, alphabet int) {
	for t := range tables {
		clear(e.freq[t][:alphabet])
	}
	symbols := e.symbols
	for _, t := range e.groups {
		group := symbols[:min(groupSize, len(symbols))]
		symbols = symbols[len(group):]
		freq := &e.freq[t]
		for _, s := range group {
			freq[s]++
		}
	}
}

// codeLengths gives every symbol, used or not, a Huffman code length of at most
// limit. When the tree grows deeper the counts are halved and it is built again.
func codeLengths(lengths []uint8, freq []uint32, limit int) {
	n := len(lengths)
	var leaf [maxSymbols]uint64 // weight<<16 | symbol
	for s, f := range freq {
		leaf[s] = uint64(max(f, 1))<<16 | uint64(s)
	}
	leaves := leaf[:n]
	for {
		slices.Sort(leaves)
		// Nodes 0 to n-1 are the leaves in order, the rest the merges, which
		// are made in order of weight.
		var weight [2 * maxSymbols]uint64
		var parent [2 * maxSymbols]uint16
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
		var depth [2 * maxSymbols]uint16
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
