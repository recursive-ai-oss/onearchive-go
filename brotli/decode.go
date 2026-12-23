package brotli

import (
	"io"
	"recursiveai.org/go/onearchive/internal/brotlibits"

	"recursiveai.org/go/onearchive/internal/core"
)

// The decoder is a state machine that can stop wherever the input or the output
// buffer runs out. Each stage reads one unit, a header field or a symbol with
// its extra bits, or resumes a copy.
const (
	stageStream    = iota // the window size
	stageMeta             // a meta-block header
	stageSkip             // the content of a metadata block
	stageRaw              // the content of an uncompressed meta-block
	stageTypes            // block types and counts, one category at a time
	stageParams           // distance parameters and context modes
	stageMapHeader        // the head of a context map
	stageMap              // its entries
	stageTrees            // the prefix codes, one at a time
	stageCommand          // an insert-and-copy length
	stageLiterals         // the literals of a command
	stageDistance         // the distance of a command
	stageCopy             // a copy from the window
	stageWord             // a dictionary word
	stageDone
)

type status int

const (
	statusNext  status = iota // the stage changed; go on
	statusInput               // more input is needed
	statusFull                // the output buffer is full
	statusEnd                 // the stream ended
	statusError               // decoder.err is set
)

// The three block categories, in the order of their headers (RFC 7932 9.2).
const (
	literalCategory = iota
	commandCategory
	distanceCategory
	numCategories
)

const (
	numLengthCodes = 26 // block count codes
	maxBlockTypes  = 256
	maxWindowBits  = 24
)

// The base values and extra bits of the insert length, copy length and block
// count codes (RFC 7932 5 and 6).
var (
	insertBase  = [24]uint32{0, 1, 2, 3, 4, 5, 6, 8, 10, 14, 18, 26, 34, 50, 66, 98, 130, 194, 322, 578, 1090, 2114, 6210, 22594}
	insertExtra = [24]uint8{0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 12, 14, 24}
	copyBase    = [24]uint32{2, 3, 4, 5, 6, 7, 8, 9, 10, 12, 14, 18, 22, 30, 38, 54, 70, 102, 134, 198, 326, 582, 1094, 2118}
	copyExtra   = [24]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 24}
	blockBase   = [numLengthCodes]uint32{1, 5, 9, 13, 17, 25, 33, 41, 49, 65, 81, 97, 113, 145, 177, 209, 241, 305, 369, 497, 753, 1265, 2289, 4337, 8433, 16625}
	blockExtra  = [numLengthCodes]uint8{2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 6, 6, 7, 8, 9, 10, 11, 12, 13, 24}
	// The first insert and copy length codes of each group of 64
	// insert-and-copy symbols (RFC 7932 5).
	cellInsert = [11]uint8{0, 0, 0, 0, 8, 8, 0, 16, 8, 16, 16}
	cellCopy   = [11]uint8{0, 8, 0, 8, 0, 8, 16, 0, 16, 8, 16}
)

// lengthLengthTable is the fixed code of those lengths.
var lengthLengthTable = brotlibits.AppendTable(nil, []uint8{2, 4, 3, 2, 2, 4})

// contextLookup gives the context of a literal in each context mode (RFC 7932
// 7.1) as contextLookup[mode][p1] | contextLookup[mode][256+p2], p1 being the
// last byte and p2 the one before.
var contextLookup = func() (t [4][512]uint8) {
	for i := 0; i < 256; i++ {
		t[0][i] = uint8(i) & 63
		t[1][i] = uint8(i) >> 2
		t[2][i], t[2][256+i] = brotlibits.CtxLut0[i], brotlibits.CtxLut1[i]
		t[3][i], t[3][256+i] = brotlibits.CtxLut2[i]<<3, brotlibits.CtxLut2[i]
	}
	return
}()

type decoder struct {
	brotlibits.Buffer
	dropped int64 // input bytes discarded before in
	// unmetered is where the output not yet counted against the limits starts.
	unmetered int

	// Output is written at out[op]; out[base:op] is the history. A negative
	// base means that out is a Reader's window that has wrapped: the history
	// before out[0] is at its end.
	out      []byte
	op, base int

	limits Limits
	err    error

	stage  int
	window int // the largest backward distance into the output
	last   bool
	mlen   int // bytes left in the meta-block, or to skip

	// Meta-block state.
	i          int // category, context map or prefix code being read
	j          int // position in it
	types      [numCategories]int
	btype      [numCategories]int
	prevType   [numCategories]int
	left       [numCategories]int // symbols left in the block
	typeTable  [numCategories]int // offsets in arena
	countTable [numCategories]int
	npostfix   uint
	ndirect    int
	modes      [maxBlockTypes]uint8
	trees      [numCategories]int // number of literal, command and distance codes
	rlemax     int
	mapTable   int
	litMap     [64 * maxBlockTypes]uint8
	distMap    [4 * maxBlockTypes]uint8
	codes      [numCategories][maxBlockTypes]int32 // offsets in arena
	arena      []uint32
	wide       []uint64                // the command and distance tables for fast
	wideCodes  [2][maxBlockTypes]int32 // their offsets in wide
	lit        literalTables           // of block type litType
	litType    int                     // -1 if lit and litOne are stale
	litOne     int                     // the code of all contexts of litType, or -1

	// Command state.
	ring     [4]int // last distances, the latest first
	insert   int
	copyLen  int
	dist     int
	implicit bool
	word     []byte
	wordBuf  [brotlibits.MaxTransformed]byte
}

// reset prepares for a new stream. The input and output are set by the caller.
func (d *decoder) reset() {
	d.stage, d.err = stageStream, nil
	d.Buffer = brotlibits.Buffer{}
	d.dropped = 0
	d.op, d.base = 0, 0
	d.ring = [4]int{4, 11, 15, 16}
	d.last, d.mlen = false, 0
}

// offset is the number of input bytes used.
func (d *decoder) offset() int64 { return d.dropped + int64(d.Pos()) }

func (d *decoder) fail(expected string) status {
	if d.Short {
		return statusInput
	}
	if d.err == nil {
		d.err = &FormatError{Format: format, Offset: d.offset(), Expected: expected}
	}
	return statusError
}

func (d *decoder) truncated() error {
	return &FormatError{Format: format, Offset: d.dropped + int64(len(d.In)), Expected: "the rest of the stream", Err: io.ErrUnexpectedEOF}
}

// step decodes until the input or the output buffer runs out, the stream ends
// or an error is met. meter bounds the declared lengths.
func (d *decoder) step(meter *core.Meter) status {
	d.unmetered = d.op
	for {
		if d.stage >= stageCommand {
			if d.stage == stageDone {
				return statusEnd
			}
			if s := d.commands(); s != statusNext {
				return s
			}
			continue
		}
		m, size := d.Mark(), len(d.arena)
		var s status
		switch d.stage {
		case stageStream:
			s = d.streamHeader()
		case stageMeta:
			s = d.metaHeader(meter)
		case stageSkip, stageRaw:
			if s = d.raw(); s != statusNext {
				return s
			}
			continue
		case stageTypes:
			s = d.blockTypes()
		case stageParams:
			s = d.params()
		case stageMapHeader:
			s = d.mapHeader()
		case stageMap:
			if s = d.contextMap(); s != statusNext {
				return s // it keeps its own place
			}
			continue
		case stageTrees:
			s = d.tree()
		}
		if s != statusNext {
			if s == statusInput {
				d.Restore(m)
				d.arena = d.arena[:size]
			}
			return s
		}
	}
}

// streamHeader reads WBITS (RFC 7932 9.1).
func (d *decoder) streamHeader() status {
	wbits := 16
	if d.Read(1) != 0 {
		if n := d.Read(3); n != 0 {
			wbits = 17 + int(n)
		} else {
			switch n = d.Read(3); n {
			case 0:
				wbits = 17
			case 1:
				return d.fail("a window size of 10 to 24 bits")
			default:
				wbits = 8 + int(n)
			}
		}
	}
	if d.Short {
		return statusInput
	}
	d.window = 1<<wbits - 16
	if err := core.CheckWindow(d.limits, format, uint64(d.window), DefaultMaxWindowSize); err != nil {
		d.err = err
		return statusError
	}
	d.stage = stageMeta
	return statusNext
}

// metaHeader reads the head of a meta-block (RFC 7932 9.2).
func (d *decoder) metaHeader(meter *core.Meter) status {
	last := d.Read(1) != 0
	if last && d.Read(1) != 0 {
		if !d.Align() {
			return d.fail("zero bits to the end of the last byte")
		}
		if d.Short {
			return statusInput
		}
		d.stage = stageDone
		return statusNext
	}
	nibbles := d.Read(2)
	if nibbles == 3 { // metadata
		if d.Read(1) != 0 {
			return d.fail("a zero reserved bit")
		}
		n := d.Read(2)
		skip := 0
		for i := uint32(0); i < n; i++ {
			b := d.Read(8)
			if i == n-1 && n > 1 && b == 0 {
				return d.fail("a metadata length in as few bytes as it needs")
			}
			skip |= int(b) << (8 * i)
		}
		if n > 0 {
			skip++
		}
		if !d.Align() {
			return d.fail("zero bits before metadata")
		}
		if d.Short {
			return statusInput
		}
		d.last, d.mlen, d.stage = last, skip, stageSkip
		return statusNext
	}
	nibbles += 4
	mlen := 0
	for i := uint32(0); i < nibbles; i++ {
		v := d.Read(4)
		if i == nibbles-1 && nibbles > 4 && v == 0 {
			return d.fail("a meta-block length in as few nibbles as it needs")
		}
		mlen |= int(v) << (4 * i)
	}
	mlen++
	raw := !last && d.Read(1) != 0
	if raw && !d.Align() {
		return d.fail("zero bits before uncompressed data")
	}
	if d.Short {
		return statusInput
	}
	// The declared length is refused before any of it is produced.
	if err := declare(meter, d.op-d.unmetered+mlen, d.offset()); err != nil {
		d.err = err
		return statusError
	}
	d.last, d.mlen = last, mlen
	if raw {
		d.stage = stageRaw
	} else {
		d.arena, d.wide = d.arena[:0], d.wide[:0]
		d.i, d.stage = 0, stageTypes
	}
	return statusNext
}

// raw skips metadata or copies uncompressed data.
func (d *decoder) raw() status {
	d.Unload()
	n := min(d.mlen, len(d.In)-d.IP)
	if d.stage == stageRaw {
		n = copy(d.out[d.op:], d.In[d.IP:d.IP+n])
		d.op += n
	}
	d.IP += n
	d.mlen -= n
	if d.mlen > 0 {
		if d.IP == len(d.In) {
			return statusInput
		}
		return statusFull
	}
	d.endMetaBlock()
	return statusNext
}

// endMetaBlock follows the last byte of a meta-block. The padding after the
// last one is checked by commands, which alone leaves bits over.
func (d *decoder) endMetaBlock() {
	if d.last {
		d.stage = stageDone
	} else {
		d.stage = stageMeta
	}
}

// blockCount reads NBLTYPES or NTREES, 1 to 256 (RFC 7932 9.2).
func (d *decoder) blockCount() int {
	if d.Read(1) == 0 {
		return 1
	}
	n := d.Read(3)
	return 1<<n + 1 + int(d.Read(uint(n)))
}

func (d *decoder) readBlockLength(c int) int {
	s := d.Symbol(d.arena[d.countTable[c]:])
	return int(blockBase[s]) + int(d.Read(uint(blockExtra[s])))
}

// blockTypes reads the block type header of category d.i.
func (d *decoder) blockTypes() status {
	c := d.i
	n := d.blockCount()
	count := 1 << 30 // more than a meta-block can use
	if n > 1 {
		var ok status
		if d.typeTable[c], ok = d.prefixCode(n + 2); ok != statusNext {
			return ok
		}
		if d.countTable[c], ok = d.prefixCode(numLengthCodes); ok != statusNext {
			return ok
		}
		count = d.readBlockLength(c)
	}
	if d.Short {
		return statusInput
	}
	d.types[c], d.btype[c], d.prevType[c], d.left[c] = n, 0, 1, count
	if d.i++; d.i == numCategories {
		d.stage = stageParams
	}
	return statusNext
}

// switchBlock reads a block switch command (RFC 7932 6).
func (d *decoder) switchBlock(c int) status {
	m := d.Mark()
	if d.types[c] < 2 {
		d.left[c] = 1 << 30
		return statusNext
	}
	s := d.Symbol(d.arena[d.typeTable[c]:])
	count := d.readBlockLength(c)
	if d.Short {
		d.Restore(m)
		return statusInput
	}
	var t int
	switch s {
	case 0:
		t = d.prevType[c]
	case 1:
		if t = d.btype[c] + 1; t == d.types[c] {
			t = 0
		}
	default:
		t = s - 2
	}
	d.prevType[c], d.btype[c], d.left[c] = d.btype[c], t, count
	return statusNext
}

// params reads NPOSTFIX, NDIRECT and the context modes.
func (d *decoder) params() status {
	npostfix := uint(d.Read(2))
	ndirect := int(d.Read(4)) << npostfix
	for i := range d.modes[:d.types[literalCategory]] {
		d.modes[i] = uint8(d.Read(2))
	}
	if d.Short {
		return statusInput
	}
	d.npostfix, d.ndirect = npostfix, ndirect
	d.i, d.stage = 0, stageMapHeader
	return statusNext
}

// contexts returns the map being read: the literal one, then the distance one.
func (d *decoder) contexts() []uint8 {
	if d.i == 0 {
		return d.litMap[:64*d.types[literalCategory]]
	}
	return d.distMap[:4*d.types[distanceCategory]]
}

// mapHeader reads NTREES and the head of its context map (RFC 7932 7.3).
func (d *decoder) mapHeader() status {
	n := d.blockCount()
	rlemax, table := 0, 0
	if n > 1 {
		if d.Read(1) != 0 {
			rlemax = int(d.Read(4)) + 1
		}
		var ok status
		if table, ok = d.prefixCode(n + rlemax); ok != statusNext {
			return ok
		}
	}
	if d.Short {
		return statusInput
	}
	c := literalCategory
	if d.i == 1 {
		c = distanceCategory
	}
	d.trees[c], d.rlemax, d.mapTable, d.j = n, rlemax, table, 0
	if n > 1 {
		d.stage = stageMap
	} else {
		clear(d.contexts())
		d.nextMap()
	}
	return statusNext
}

func (d *decoder) nextMap() {
	if d.i++; d.i < 2 {
		d.stage = stageMapHeader
		return
	}
	d.trees[commandCategory] = d.types[commandCategory]
	d.i, d.j, d.stage = 0, 0, stageTrees
}

// contextMap reads the entries of a context map and its move-to-front bit.
func (d *decoder) contextMap() status {
	m := d.contexts()
	table := d.arena[d.mapTable:]
	for d.j < len(m) {
		mark := d.Mark()
		s := d.Symbol(table)
		run, v := 1, 0
		if s > d.rlemax {
			v = s - d.rlemax
		} else if s > 0 {
			run = 1<<s + int(d.Read(uint(s)))
		}
		if d.Short {
			d.Restore(mark)
			return statusInput
		}
		if run > len(m)-d.j {
			return d.fail("a run of zeros within the context map")
		}
		for i := range m[d.j : d.j+run] {
			m[d.j+i] = uint8(v)
		}
		d.j += run
	}
	mark := d.Mark()
	imtf := d.Read(1) != 0
	if d.Short {
		d.Restore(mark)
		return statusInput
	}
	if imtf {
		inverseMoveToFront(m)
	}
	d.nextMap()
	return statusNext
}

func inverseMoveToFront(m []uint8) {
	var mtf [256]uint8
	for i := range mtf {
		mtf[i] = uint8(i)
	}
	for i, index := range m {
		v := mtf[index]
		m[i] = v
		copy(mtf[1:int(index)+1], mtf[:index])
		mtf[0] = v
	}
}

// tree reads prefix code d.j of group d.i: literals, commands, distances.
func (d *decoder) tree() status {
	size := 256
	switch d.i {
	case commandCategory:
		size = brotlibits.MaxAlphabet
	case distanceCategory:
		size = 16 + d.ndirect + 48<<d.npostfix
	}
	offset, s := d.prefixCode(size)
	if s != statusNext {
		return s
	}
	d.codes[d.i][d.j] = int32(offset)
	switch d.i {
	case commandCategory:
		d.wideCodes[0][d.j] = d.widen(offset, commandEntry)
	case distanceCategory:
		d.wideCodes[1][d.j] = d.widen(offset, distanceEntry)
	}
	if d.j++; d.j == d.trees[d.i] {
		d.j = 0
		if d.i++; d.i == numCategories {
			d.stage, d.litType = stageCommand, -1
		}
	}
	return statusNext
}

// prefixCode reads a prefix code over an alphabet of the given size (RFC 7932
// 3.4 and 3.5) and returns the offset of its table in the arena.
func (d *decoder) prefixCode(size int) (int, status) {
	var lengths [brotlibits.MaxAlphabet]uint8
	skip := int(d.Read(2))
	if skip == 1 {
		n := int(d.Read(2)) + 1
		abits := uint(0)
		for 1<<abits < size {
			abits++
		}
		var symbols [4]int
		for i := range symbols[:n] {
			s := int(d.Read(abits))
			if s >= size {
				return 0, d.fail("a symbol of the alphabet in a simple prefix code")
			}
			symbols[i] = s
		}
		codeLengths := [4]uint8{1, 1}
		switch n {
		case 3:
			codeLengths = [4]uint8{1, 2, 2}
		case 4:
			if d.Read(1) == 0 {
				codeLengths = [4]uint8{2, 2, 2, 2}
			} else {
				codeLengths = [4]uint8{1, 2, 3, 3}
			}
		}
		if d.Short {
			return 0, statusInput
		}
		for i := range symbols[:n] {
			if lengths[symbols[i]] != 0 {
				return 0, d.fail("distinct symbols in a simple prefix code")
			}
			lengths[symbols[i]] = codeLengths[i]
		}
	} else {
		if s := d.complexLengths(lengths[:size], skip); s != statusNext {
			return 0, s
		}
	}
	offset := len(d.arena)
	d.arena = brotlibits.AppendTable(d.arena, lengths[:size])
	return offset, statusNext
}

// complexLengths reads the code lengths of a complex prefix code.
func (d *decoder) complexLengths(lengths []uint8, skip int) status {
	var lengthLengths [18]uint8
	space, n := 32, 0
	for _, s := range brotlibits.CodeLengthOrder[skip:] {
		if space <= 0 {
			break
		}
		if l := uint8(d.Symbol(lengthLengthTable)); l != 0 {
			lengthLengths[s] = l
			space -= 32 >> l
			n++
		}
	}
	if d.Short {
		return statusInput
	}
	if n != 1 && space != 0 {
		return d.fail("a complete code length code")
	}
	var scratch [1 << brotlibits.RootBits]uint32
	table := brotlibits.AppendTable(scratch[:0], lengthLengths[:])
	space = 1 << brotlibits.MaxCodeLength
	previous := uint8(8)            // the last length that was not zero
	repeat, repeated := 0, uint8(0) // the run a repeat code may extend
	for i := 0; i < len(lengths) && space > 0; {
		s := d.Symbol(table)
		if d.Short {
			return statusInput
		}
		if s < 16 {
			repeat = 0
			lengths[i] = uint8(s)
			i++
			if s != 0 {
				previous = uint8(s)
				space -= 1 << brotlibits.MaxCodeLength >> s
			}
			continue
		}
		extra, l := uint(2), previous
		if s == 17 {
			extra, l = 3, 0
		}
		if l != repeated {
			repeat, repeated = 0, l
		}
		old := repeat
		if repeat > 0 {
			repeat = (repeat - 2) << extra
		}
		repeat += int(d.Read(extra)) + 3
		if d.Short {
			return statusInput
		}
		n := repeat - old
		if n > len(lengths)-i {
			return d.fail("code lengths within the alphabet")
		}
		for end := i + n; i < end; i++ {
			lengths[i] = l
		}
		if l != 0 {
			space -= n << brotlibits.MaxCodeLength >> l
		}
	}
	if space != 0 {
		return d.fail("code lengths that fill the code space exactly")
	}
	return statusNext
}
