package bzip2core

import (
	"errors"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

// BlockWriter writes the bits of a bzip2 stream, most significant first: the
// header, sorted blocks and the end. Bytes collect in it until the caller takes
// them. The zero value is ready.
type BlockWriter struct {
	// MaxCodeLength bounds the code lengths of the blocks, MinCodeLength to
	// MaxCodeLength; 0 means DefaultMaxCodeLength.
	MaxCodeLength int

	out  []byte
	off  int   // bytes of out already discarded
	gone int64 // bytes written and no longer in out[off:]
	acc  uint64
	n    uint // bits in acc not yet in out; below 32 between calls

	symbols []uint16
	chooser TableChooser
}

// Reset drops what has been written and makes the writer append to dst, which
// may already hold data of the caller's; those bytes count as waiting in Bytes
// but not in BitLen. Reset(nil) is a fresh start; Reset(w.Bytes()[:0]) one that
// keeps the memory.
func (w *BlockWriter) Reset(dst []byte) {
	w.out, w.off, w.gone = dst, 0, -int64(len(dst))
	w.acc, w.n = 0, 0
}

// Bytes returns the whole bytes written and not yet discarded. The slice is
// valid until the next call that writes, discards or resets.
func (w *BlockWriter) Bytes() []byte {
	for w.n >= 8 {
		w.n -= 8
		w.out = append(w.out, byte(w.acc>>w.n))
	}
	return w.out[w.off:]
}

// Discard drops the first n bytes of Bytes, after the caller has used them.
// n is bounded to what is there.
func (w *BlockWriter) Discard(n int) {
	n = max(0, min(n, len(w.Bytes())))
	w.off += n
	w.gone += int64(n)
	switch {
	case w.off == len(w.out):
		w.out, w.off = w.out[:0], 0
	case w.off > len(w.out)/2:
		w.out, w.off = w.out[:copy(w.out, w.out[w.off:])], 0
	}
}

// BitLen is the number of bits written since the last Reset, discarded ones
// included.
func (w *BlockWriter) BitLen() int64 {
	return 8*(w.gone+int64(len(w.out)-w.off)) + int64(w.n)
}

// put appends the low k bits of v, which has no others. k is at most 32.
func (w *BlockWriter) put(v uint32, k uint) {
	w.acc = w.acc<<k | uint64(v)
	w.n += k
	if w.n >= 32 {
		w.n -= 32
		u := uint32(w.acc >> w.n)
		w.out = append(w.out, byte(u>>24), byte(u>>16), byte(u>>8), byte(u))
	}
}

// WriteBits writes the low n bits of v, the most significant first; n is from 0
// to 32.
func (w *BlockWriter) WriteBits(v uint32, n int) error {
	if n < 0 || n > 32 {
		return errors.New("bzip2core: a write of more than 32 bits, or less than none")
	}
	w.put(uint32(uint64(v)&(1<<n-1)), uint(n))
	return nil
}

// Align pads with zero bits to a byte boundary.
func (w *BlockWriter) Align() {
	if r := w.n % 8; r != 0 {
		w.put(0, 8-r)
	}
}

// WriteHeader writes the start of a stream of a level from 1 to 9, which says
// that no block holds more than level*100000 symbols after the sort.
func (w *BlockWriter) WriteHeader(level int) error {
	if level < 1 || level > 9 {
		return core.Invalid(errors.New("bzip2core: the level must be from 1 to 9"))
	}
	w.put('B'<<16|'Z'<<8|'h', 24)
	w.put(uint32('0'+level), 8)
	return nil
}

// WriteEnd ends a stream with the CRC of its blocks, combined with CombineCRC,
// and pads it to a whole byte.
func (w *BlockWriter) WriteEnd(crc uint32) {
	w.put(uint32(EndMagic>>24), 24)
	w.put(uint32(EndMagic&0xffffff), 24)
	w.put(crc, 32)
	w.Align()
}

// WriteBlock writes one block: column and origin are what BlockSorter.Sort
// gave for it, and crc is that of the input it stands for. The column must have
// from 1 to MaxBlockSize bytes, origin must be a row of it, and
// w.MaxCodeLength must be valid; otherwise nothing is written.
func (w *BlockWriter) WriteBlock(column []byte, origin int, crc uint32) error {
	limit := w.MaxCodeLength
	if limit == 0 {
		limit = DefaultMaxCodeLength
	}
	switch {
	case limit < MinCodeLength || limit > MaxCodeLength:
		return core.Invalid(errors.New("bzip2core: the longest code must be from 9 to 20 bits"))
	case len(column) == 0 || len(column) > MaxBlockSize:
		return errors.New("bzip2core: a block of 1 to 900000 bytes")
	case origin < 0 || origin >= len(column):
		return errors.New("bzip2core: the original row is outside the block")
	}

	var inUse [256]bool
	for _, c := range column {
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
	w.moveToFront(column, &rank, used)
	c := &w.chooser
	c.choose(w.symbols, used+2, limit)

	w.put(uint32(BlockMagic>>24), 24)
	w.put(uint32(BlockMagic&0xffffff), 24)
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

	w.put(uint32(c.tables), 3)
	w.put(uint32(len(c.groups)), 15)
	order := [MaxTables]uint8{0, 1, 2, 3, 4, 5}
	for _, t := range c.groups {
		j := 0
		for order[j] != t {
			j++
		}
		copy(order[1:j+1], order[:j])
		order[0] = t
		w.put((1<<j-1)<<1, uint(j+1))
	}

	var codes [MaxTables][MaxSymbols]uint32 // code<<8 | length
	for t := range c.tables {
		lengths := c.length[t][:used+2]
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

	symbols := w.symbols
	for _, t := range c.groups {
		group := symbols[:min(GroupSize, len(symbols))]
		symbols = symbols[len(group):]
		table := &codes[t]
		for _, s := range group {
			v := table[s]
			w.put(v>>8, uint(v&0xff))
		}
	}
	return nil
}

// moveToFront turns column into the symbols to code: the place of each byte in
// a list of the bytes by last use, runs of the front place written as their
// length in bijective base 2, and an end symbol.
func (w *BlockWriter) moveToFront(column []byte, rank *[256]uint8, used int) {
	out := slices.Grow(w.symbols[:0], len(column)+1)
	var list MoveToFront // of ranks
	for i := range list.list {
		list.list[i] = uint8(i)
	}
	run := 0
	flush := func() {
		for run > 0 {
			run--
			out = append(out, uint16(run&1))
			run >>= 1
		}
	}
	for _, c := range column {
		r := rank[c]
		if list.list[0] == r {
			run++
			continue
		}
		flush()
		out = append(out, uint16(list.toFront(r)+1))
	}
	flush()
	w.symbols = append(out, uint16(used+1))
}
