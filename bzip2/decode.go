package bzip2

import (
	"io"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

// maxSteps bounds the steps of the walk from one code length to the next. A
// writer that goes straight there needs at most 19; the bzip2 tool accepts any
// number, which would let a header of any size stand for one block.
const maxSteps = 40

// decoder is the state shared by Reader and Decompress.
type decoder struct {
	br    bitReader
	cfg   readerConfig
	meter core.Meter

	streams   int  // streams finished
	inStream  bool // between a stream header and its end marker
	inBlock   bool // a block has output or checks outstanding
	paused    bool // at the end of a stream, with WithSingleStream
	done      bool
	blockSize int // limit of this stream's blocks

	// The block being delivered. tt holds for each position of the last
	// column its byte, and above it the position that follows in the inverse
	// sort.
	tt         []uint32
	pos        uint32
	size, left int // symbols in the block, and those not yet delivered
	last       byte
	run        int // equal bytes just delivered, up to 4
	repeat     int // copies of last still to deliver
	flipAt     int // next position a randomised block flips; -1 if not one
	flips      int

	crc, blockCRC, streamCRC uint32
	blockAt                  int64 // input offset of the block, for errors

	selectors []uint8
	tables    [maxTables]huffmanDecoder
	lengths   [maxSymbols]uint8
}

// reset prepares for new input, keeping the buffers. The bit reader is set by
// the caller.
func (d *decoder) reset() {
	l := d.cfg.limits
	if l.MaxExpansionRatio == 0 {
		// Blocks of one repeated byte expand beyond any useful default.
		l.MaxExpansionRatio = Unlimited
	}
	d.meter = core.NewMeter(l, "bzip2", "")
	d.streams, d.inStream, d.inBlock, d.paused, d.done = 0, false, false, false, false
}

// read delivers decoded bytes into p. It returns what one block can give before
// it reads any more input.
func (d *decoder) read(p []byte) (int, error) {
	for {
		if d.inBlock {
			if d.left > 0 || d.repeat > 0 {
				// One byte more than the limit allows is enough to see it passed.
				if room := d.meter.Room(); int64(len(p)) > room {
					p = p[:room+1]
				}
				n := d.drain(p)
				if n == 0 {
					continue
				}
				if !d.cfg.noChecksum {
					d.crc = updateCRC(d.crc, p[:n])
				}
				if err := d.meter.Add(n, d.br.offset()); err != nil {
					return 0, err
				}
				return n, nil
			}
			if err := d.endBlock(); err != nil {
				return 0, err
			}
		}
		if err := d.next(); err != nil {
			return 0, err
		}
	}
}

// pending reports whether the current block has bytes left to deliver.
func (d *decoder) pending() bool { return d.inBlock && (d.left > 0 || d.repeat > 0) }

// drain undoes the last stage, runs of four bytes and a count, into p.
func (d *decoder) drain(p []byte) int {
	tt, pos, left := d.tt, d.pos, d.left
	last, run := d.last, d.run
	i := 0
	for i < len(p) {
		if d.repeat > 0 {
			fill := p[i:]
			if len(fill) > d.repeat {
				fill = fill[:d.repeat]
			}
			for j := range fill {
				fill[j] = last
			}
			i += len(fill)
			d.repeat -= len(fill)
			continue
		}
		if left == 0 {
			break
		}
		w := tt[pos]
		b := byte(w)
		pos = w >> 8
		if d.size-left == d.flipAt {
			b ^= 1
			d.flips++
			d.flipAt += int(randomGaps[d.flips&511])
		}
		left--
		if run == 4 {
			d.repeat = int(b)
			run = 0
			continue
		}
		if b == last && run > 0 {
			run++
		} else {
			last, run = b, 1
		}
		p[i] = b
		i++
	}
	d.pos, d.left, d.last, d.run = pos, left, last, run
	return i
}

func (d *decoder) endBlock() error {
	d.inBlock = false
	if d.run == 4 {
		return formatError(d.blockAt, "a repeat count after four equal bytes at the end of a block")
	}
	if !d.cfg.noChecksum && ^d.crc != d.blockCRC {
		return &ChecksumError{Format: "bzip2", Offset: d.blockAt, Checksum: "block CRC"}
	}
	d.streamCRC = combineCRC(d.streamCRC, d.blockCRC)
	return nil
}

// next reads up to and including the next block, or returns io.EOF.
func (d *decoder) next() error {
	for {
		if d.done || d.paused {
			return io.EOF
		}
		if !d.inStream {
			if err := d.streamHeader(); err != nil {
				return err
			}
		}
		at := d.br.offset()
		magic, ok := d.br.bits(48)
		if !ok {
			return d.br.short("a block or the end of the stream")
		}
		switch magic {
		case blockMagic:
			d.blockAt = at
			return d.block()
		case endMagic:
			crc, ok := d.br.bits(32)
			if !ok {
				return d.br.short("the stream CRC")
			}
			if !d.cfg.noChecksum && uint32(crc) != d.streamCRC {
				return &ChecksumError{Format: "bzip2", Offset: at, Checksum: "stream CRC"}
			}
			d.br.align()
			d.inStream = false
			d.streams++
			d.paused = d.cfg.single
		default:
			return formatError(at, "a block or the end of the stream")
		}
	}
}

// streamHeader reads "BZh" and the level. After the first stream it returns
// io.EOF if the input ends, or if it holds something else that may be ignored.
func (d *decoder) streamHeader() error {
	br := &d.br
	at := br.offset()
	br.fill(32)
	if br.err != nil && br.err != io.EOF && br.n < 32 {
		return br.err
	}
	if br.n == 0 && d.streams > 0 {
		d.done = true
		return io.EOF
	}
	const magic = 'B'<<16 | 'Z'<<8 | 'h'
	if br.n < 24 || br.acc>>40 != magic {
		if d.cfg.trailing && d.streams > 0 {
			d.done = true
			return io.EOF
		}
		if br.n < 24 && br.acc == uint64(magic)>>(24-br.n)<<(64-br.n) {
			return br.short("a stream header")
		}
		return formatError(at, `a stream starting with "BZh"`)
	}
	v, ok := br.bits(32)
	if !ok {
		return br.short("a block size digit")
	}
	level := int(v&0xff) - '0'
	if level < 1 || level > 9 {
		return formatError(at+3, "a block size digit from 1 to 9")
	}
	d.blockSize = level * blockUnit
	if err := core.CheckWindow(d.cfg.limits, "bzip2", uint64(d.blockSize), 9*blockUnit); err != nil {
		return err
	}
	d.inStream, d.streamCRC = true, 0
	return nil
}

// block reads one block after its marker and prepares it for delivery.
func (d *decoder) block() error {
	br := &d.br
	crc, ok1 := br.bits(32)
	randomised, ok2 := br.bit()
	origin, ok3 := br.bits(24)
	rows, ok4 := br.bits(16)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return br.short("a block header")
	}
	// The bytes in use, ascending: the initial move-to-front list.
	var front [256]byte
	used := 0
	for i := range 16 {
		if rows&(0x8000>>i) == 0 {
			continue
		}
		row, ok := br.bits(16)
		if !ok {
			return br.short("the map of bytes in use")
		}
		for j := range 16 {
			if row&(0x8000>>j) != 0 {
				front[used&0xff] = byte(16*i + j)
				used++
			}
		}
	}
	if used == 0 {
		return formatError(br.offset(), "at least one byte in use")
	}
	alphabet := used + 2

	nTables, ok1 := br.bits(3)
	nSelectors, ok2 := br.bits(15)
	if !ok1 || !ok2 {
		return br.short("the table and selector counts")
	}
	if nTables < 2 || nTables > maxTables {
		return formatError(br.offset(), "2 to 6 code tables")
	}
	if nSelectors == 0 {
		return formatError(br.offset(), "at least one selector")
	}
	if d.selectors == nil {
		d.selectors = make([]uint8, 0, 64)
	}
	d.selectors = d.selectors[:0]
	order := [maxTables]uint8{0, 1, 2, 3, 4, 5}
	for i := range int(nSelectors) {
		j := 0
		for {
			b, ok := br.bit()
			if !ok {
				return br.short("a selector")
			}
			if b == 0 {
				break
			}
			if j++; j >= int(nTables) {
				return formatError(br.offset(), "a selector below the table count")
			}
		}
		// Selectors beyond what any block can use are read and ignored.
		if i < maxSelectors {
			t := order[j]
			copy(order[1:j+1], order[:j])
			order[0] = t
			d.selectors = append(d.selectors, t)
		}
	}

	lengths := d.lengths[:alphabet]
	for t := range int(nTables) {
		v, ok := br.bits(5)
		if !ok {
			return br.short("a code length")
		}
		length := int(v)
		for s := range lengths {
			for steps := 0; ; steps++ {
				if length < 1 || length > maxCodeLen {
					return formatError(br.offset(), "a code length from 1 to 20")
				}
				more, ok := br.bit()
				if !ok {
					return br.short("a code length")
				}
				if more == 0 {
					break
				}
				if steps == maxSteps {
					return formatError(br.offset(), "a code length reached in at most 40 steps")
				}
				down, ok := br.bit()
				if !ok {
					return br.short("a code length")
				}
				length += 1 - 2*int(down)
			}
			lengths[s] = uint8(length)
		}
		if !d.tables[t].build(lengths) {
			return formatError(br.offset(), "code lengths that fit a prefix code")
		}
	}

	if err := d.symbols(front, used, int(nTables)); err != nil {
		return err
	}
	if int(origin) >= d.size {
		return formatError(d.blockAt, "an original row inside the block")
	}

	// Invert the sort: the rows that end in a byte, in order, are followed by
	// the rows that start with it, in order.
	var at [256]uint32
	tt := d.tt[:d.size]
	for _, w := range tt {
		at[byte(w)]++
	}
	var sum uint32
	for c, n := range at {
		at[c] = sum
		sum += n
	}
	for i := range tt {
		c := byte(tt[i])
		tt[at[c]] |= uint32(i) << 8
		at[c]++
	}
	d.pos = tt[origin] >> 8
	d.left, d.run, d.repeat = d.size, 0, 0
	d.blockCRC, d.crc = uint32(crc), crcInit
	d.flipAt, d.flips = -1, 0
	if randomised != 0 {
		d.flipAt = int(randomGaps[0]) - 2
	}
	d.inBlock = true
	return nil
}

// symbols decodes the block's symbols into d.tt and sets d.size.
func (d *decoder) symbols(front [256]byte, used, nTables int) error {
	br := &d.br
	end := uint16(used + 1)
	limit := d.blockSize
	tt := d.tt[:cap(d.tt)]
	count, run, weight := 0, 0, 1
	selector, inGroup := 0, 0
	var table *huffmanDecoder
	for {
		if inGroup == 0 {
			if selector >= len(d.selectors) {
				return formatError(br.offset(), "a selector for every group of symbols")
			}
			t := int(d.selectors[selector])
			if t >= nTables {
				return formatError(br.offset(), "a selector below the table count")
			}
			table = &d.tables[t]
			selector++
			inGroup = groupSize
		}
		inGroup--

		if br.n < maxCodeLen {
			br.fill(maxCodeLen)
		}
		var symbol uint16
		var length uint
		if e := table.fast[br.acc>>(64-fastBits)]; e != 0 {
			symbol, length = e&511, uint(e>>9)
		} else {
			symbol, length = table.long(br.acc)
		}
		if length == 0 || length > br.n {
			if br.n < maxCodeLen {
				return br.short("a symbol")
			}
			return formatError(br.offset(), "an assigned code")
		}
		br.drop(length)

		if symbol <= 1 {
			// A run of the front byte, in bijective base 2.
			run += weight << symbol
			weight <<= 1
			if run > limit-count {
				return formatError(br.offset(), "no more bytes than the block size allows")
			}
			continue
		}
		if run > 0 {
			if count+run > len(tt) {
				tt = d.grow(count, count+run)
			}
			fill := tt[count : count+run]
			for i := range fill {
				fill[i] = uint32(front[0])
			}
			count += run
			run, weight = 0, 1
		}
		if symbol == end {
			break
		}
		if count >= limit {
			return formatError(br.offset(), "no more bytes than the block size allows")
		}
		if count >= len(tt) {
			tt = d.grow(count, count+1)
		}
		j := int(symbol-1) & 0xff
		b := front[j]
		for ; j > 0; j-- {
			front[j] = front[j-1]
		}
		front[0] = b
		tt[count] = uint32(b)
		count++
	}
	if count == 0 {
		return formatError(d.blockAt, "a block that is not empty")
	}
	d.size = count
	return nil
}

// grow makes room for need entries of tt, of which used are filled. The table
// follows the blocks met rather than the size the stream header declares.
func (d *decoder) grow(used, need int) []uint32 {
	n := min(max(2*cap(d.tt), need, 1<<12), d.blockSize)
	tt := slices.Grow(d.tt[:used], n-used)
	d.tt = tt[:cap(tt)]
	return d.tt
}
