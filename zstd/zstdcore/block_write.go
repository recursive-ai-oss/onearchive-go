package zstdcore

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
)

var llCodes, mlCodes = func() (ll [64]uint8, ml [128]uint8) {
	for c := range maxLLCode + 1 {
		for v := llBase[c]; v < llBase[c]+1<<llExtra[c] && int(v) < len(ll); v++ {
			ll[v] = uint8(c)
		}
	}
	for c := range maxMLCode + 1 {
		for v := mlBase[c] - 3; v < mlBase[c]-3+1<<mlExtra[c] && int(v) < len(ml); v++ {
			ml[v] = uint8(c)
		}
	}
	return ll, ml
}()

func llCode(v uint32) uint8 {
	if v < 64 {
		return llCodes[v]
	}
	return uint8(highBit(v) + 19)
}

// mlCode returns the code of a match of v+3 bytes.
func mlCode(v uint32) uint8 {
	if v < 128 {
		return mlCodes[v]
	}
	return uint8(highBit(v) + 36)
}

const (
	alphaLL = int(LiteralsLengthAlphabet)
	alphaOF = int(OffsetAlphabet)
	alphaML = int(MatchLengthAlphabet)
)

var alphabets = [3]struct {
	kind *seqKind
	norm []int16
	log  uint
}{{&llKind, llDefault[:], defaultLLLog}, {&ofKind, ofDefault[:], defaultOFLog}, {&mlKind, mlDefault[:], defaultMLLog}}

var predefinedEncoders = func() (e [3]EncodingTable) {
	e[alphaLL].build(llDefault[:], defaultLLLog)
	e[alphaOF].build(ofDefault[:], defaultOFLog)
	e[alphaML].build(mlDefault[:], defaultMLLog)
	return e
}()

// blockState is what a compressed block leaves behind for the next one: the
// repeat offsets and the tables that may be used again.
type blockState struct {
	rep    Repeats
	huf    *HuffmanEncodingTable // nil: none yet
	tables [3]*EncodingTable     // likewise
}

// BlockKind is the form of a block (RFC 8878 3.1.1.2.2).
type BlockKind uint8

// The kinds of block.
const (
	RawBlock        BlockKind = iota // the content itself
	RLEBlock                         // one byte, repeated
	CompressedBlock                  // literals and sequences
)

// AppendBlockHeader appends the three bytes that start a block. size is the
// length of the content of a raw or RLE block and of the data of a compressed
// one, at most MaxBlockSize; last marks the frame's last block.
func AppendBlockHeader(dst []byte, kind BlockKind, size int, last bool) []byte {
	v := int(kind&3)<<1 | size<<3
	if last {
		v |= 1
	}
	return append(dst, byte(v), byte(v>>8), byte(v>>16))
}

// BlockWriter writes the blocks of one frame after another, choosing how each
// is coded and carrying the repeat offsets and tables from one compressed block
// to the next. The zero value is ready for a frame without a dictionary.
type BlockWriter struct {
	// StoreLiterals keeps literals from being Huffman coded.
	StoreLiterals bool

	blockState
	next blockState // committed when the block is used

	codes    [3][]uint8
	values   []uint32 // the offset values
	hufStore [2]HuffmanEncodingTable
	fseStore [3][2]EncodingTable
	fseTry   EncodingTable
	hufw     hufWriter
	streams  []byte
	desc     []byte
}

// Reset starts a frame: with the repeat offsets and tables of a dictionary, or,
// if e is nil, with InitialRepeats and no tables. It keeps the memory. e must
// not be changed while the frame is written.
func (w *BlockWriter) Reset(e *Entropy) {
	w.blockState, w.next = blockState{rep: InitialRepeats()}, blockState{}
	if e != nil && e.parsed {
		w.rep = e.rep
		w.huf = &e.hufEnc
		for i := range w.tables {
			w.tables[i] = &e.enc[i]
		}
	}
}

// Repeats returns the repeat offsets the next block starts from, which
// MatchFinder.Find takes.
func (w *BlockWriter) Repeats() Repeats {
	if w.rep == (Repeats{}) {
		return InitialRepeats()
	}
	return w.rep
}

// ForgetRepeats makes the next blocks write no repeat code until new distances
// have been written, for blocks compressed apart from those before them in the
// same frame, as parallel jobs are.
func (w *BlockWriter) ForgetRepeats() {
	w.rep = Repeats{MaxDistance + 2, MaxDistance + 4, MaxDistance + 6}
}

var errContent = errors.New("zstdcore: content of more than MaxBlockSize, or not the size the block decodes to")

// AppendBlock appends to dst the block that decodes to content, header
// included, in the smallest of the three forms: RLE if content is one byte
// repeated, compressed from the sequences and literals of b if that is shorter,
// and raw otherwise. A nil b leaves RLE and raw. b.Size() must be the length of
// content, which is at most MaxBlockSize; that the matches of b reproduce
// content is the caller's to know. On an error dst is returned as it was.
func (w *BlockWriter) AppendBlock(dst []byte, b *Block, content []byte, last bool) ([]byte, error) {
	n := len(content)
	if n > MaxBlockSize || b != nil && b.Size() != n {
		return dst, errContent
	}
	if n >= 2 && bytes.Equal(content[1:], content[:n-1]) {
		return append(AppendBlockHeader(dst, RLEBlock, n, last), content[0]), nil
	}
	if n > 0 && b != nil {
		at := len(dst)
		dst = append(dst, 0, 0, 0)
		var ok bool
		if dst, ok = w.compress(dst, b, n); ok {
			w.blockState = w.next
			AppendBlockHeader(dst[:at], CompressedBlock, len(dst)-at-3, last)
			return dst, nil
		}
		dst = dst[:at]
	}
	return append(AppendBlockHeader(dst, RawBlock, n, last), content...), nil
}

// compress appends the compressed block content for the sequences in b to dst.
// It reports false, leaving dst as it was, if the result would not be smaller
// than size, the length of the block.
func (w *BlockWriter) compress(dst []byte, b *Block, size int) ([]byte, bool) {
	start := len(dst)
	if w.rep == (Repeats{}) {
		w.rep = InitialRepeats()
	}
	w.next = w.blockState
	dst = w.literals(dst, b.lits)
	dst = w.sequences(dst, b.seqs)
	if len(dst)-start >= size {
		return dst[:start], false
	}
	return dst, true
}

// appendLiteralsHeader writes the header of raw (kind 0) and RLE (1) literals.
func appendLiteralsHeader(dst []byte, kind, n int) []byte {
	switch {
	case n < 32:
		return append(dst, byte(kind|n<<3))
	case n < 4096:
		return append(dst, byte(kind|1<<2|n<<4), byte(n>>4))
	}
	return append(dst, byte(kind|3<<2|n<<4), byte(n>>4), byte(n>>12))
}

func (w *BlockWriter) literals(dst, lits []byte) []byte {
	n := len(lits)
	rawLits := func() []byte { return append(appendLiteralsHeader(dst, 0, n), lits...) }
	if w.StoreLiterals || n < 8 {
		return rawLits()
	}
	var count [256]uint32
	histogram(lits, &count)
	if count[lits[0]] == uint32(n) {
		return append(appendLiteralsHeader(dst, 1, n), lits[0])
	}

	// The cheaper of the tree in force and a new one, by the size of the codes
	// and of the description.
	best, kind := n-n>>8-2, 0 // Huffman coding has to save something
	var tree *HuffmanEncodingTable
	if w.huf != nil {
		if s, ok := w.huf.size(&count); ok && s < best {
			best, kind, tree = s, 3, w.huf
		}
	}
	if n >= 64 {
		h := &w.hufStore[0]
		if h == w.huf {
			h = &w.hufStore[1]
		}
		h.build(&count, maxHuffmanBits)
		if desc, ok := w.hufw.appendTree(w.desc[:0], h); ok {
			w.desc = desc
			if s, _ := h.size(&count); s+len(desc) < best {
				kind, tree = 2, h
			}
		}
	}
	if kind == 0 {
		return rawLits()
	}
	body := w.streams[:0]
	if kind == 2 {
		body = append(body, w.desc...)
	}
	single := n < 256
	if single {
		body = tree.appendStream(body, lits)
	} else {
		body = tree.appendStreams4(body, lits)
	}
	w.streams = body
	c := len(body)
	if c >= n-2 || (single && c > 1023) {
		return rawLits()
	}
	format, width, head := 0, 10, 3
	switch {
	case single:
	case n < 1024 && c < 1024:
		format = 1
	case n < 16384 && c < 16384:
		format, width, head = 2, 14, 4
	default:
		format, width, head = 3, 18, 5
	}
	v := uint64(kind) | uint64(format)<<2 | uint64(n)<<4 | uint64(c)<<(4+width)
	for range head {
		dst = append(dst, byte(v))
		v >>= 8
	}
	w.next.huf = tree
	return append(dst, body...)
}

// histogram counts the bytes of b.
func histogram(b []byte, count *[256]uint32) {
	var c [3][256]uint32
	for ; len(b) >= 4; b = b[4:] {
		v := binary.LittleEndian.Uint32(b)
		count[byte(v)]++
		c[0][byte(v>>8)]++
		c[1][byte(v>>16)]++
		c[2][v>>24]++
	}
	for _, x := range b {
		count[x]++
	}
	for i := range count {
		count[i] += c[0][i] + c[1][i] + c[2][i]
	}
}

// table chooses how the codes of one alphabet are coded, appends the table
// description and returns the mode and the encoder.
func (w *BlockWriter) table(dst []byte, a int) ([]byte, byte, *EncodingTable) {
	codes := w.codes[a]
	n := len(codes)
	var count [maxMLCode + 1]uint32
	for _, c := range codes {
		count[c]++
	}
	distinct, top := 0, 0
	for s, c := range count {
		if c > 0 {
			distinct++
			top = s
		}
	}
	used := count[:top+1]
	mode, best := -1, uint64(1<<63)
	var enc *EncodingTable
	if a != alphaOF || top < len(ofDefault) {
		if c, ok := predefinedEncoders[a].cost(used); ok {
			mode, best, enc = 0, c, &predefinedEncoders[a]
		}
	}
	if p := w.tables[a]; p != nil {
		if c, ok := p.cost(used); ok && c <= best {
			mode, best, enc = 3, c, p
		}
	}
	if distinct == 1 && (8<<8 < best) {
		mode = 1
	}
	// A new table pays for its description only over some number of symbols.
	store := &w.fseStore[a][0]
	if store == w.tables[a] {
		store = &w.fseStore[a][1]
	}
	if distinct > 1 && (mode < 0 || n >= 24) {
		k := alphabets[a].kind
		var norm [maxMLCode + 1]int16
		log := tableLog(n, distinct, k.maxLog)
		normalize(norm[:], used, uint32(n), log)
		desc := appendNorm(w.desc[:0], norm[:top+1], log)
		w.desc = desc
		w.fseTry.build(norm[:top+1], log)
		if c, ok := w.fseTry.cost(used); ok && c+uint64(len(desc))<<11 < best {
			*store = w.fseTry
			return append(dst, desc...), 2, store
		}
	}
	if mode < 0 || mode == 1 {
		store.single(top)
		return append(dst, byte(top)), 1, store
	}
	return dst, byte(mode), enc
}

func (w *BlockWriter) sequences(dst []byte, seqs []Sequence) []byte {
	n := len(seqs)
	switch {
	case n < 128:
		dst = append(dst, byte(n))
		if n == 0 {
			return dst
		}
	case n < 0x7F00:
		dst = append(dst, byte(n>>8+128), byte(n))
	default:
		dst = append(dst, 255, byte(n-0x7F00), byte((n-0x7F00)>>8))
	}
	for a := range w.codes {
		w.codes[a] = slices.Grow(w.codes[a][:0], n)[:n]
	}
	w.values = slices.Grow(w.values[:0], n)[:n]
	ll, of, ml := w.codes[alphaLL][:n], w.codes[alphaOF][:n], w.codes[alphaML][:n]
	values := w.values[:n]
	rep := w.next.rep
	for i, s := range seqs {
		v := rep.Code(s.Distance, s.Literals)
		values[i] = v
		ll[i], of[i], ml[i] = llCode(s.Literals), uint8(highBit(v)), mlCode(s.Length-3)
	}
	w.next.rep = rep

	modes := len(dst)
	dst = append(dst, 0)
	var enc [3]*EncodingTable
	for a := range enc {
		var mode byte
		dst, mode, enc[a] = w.table(dst, a)
		dst[modes] |= mode << (6 - 2*a)
		w.next.tables[a] = enc[a]
	}

	// The decoder reads from the end, so the sequences go in from the last.
	bw := bitWriter{out: dst}
	lle, ofe, mle := enc[alphaLL], enc[alphaOF], enc[alphaML]
	i := n - 1
	llState := uint32(lle.symbol[ll[i]].first)
	ofState := uint32(ofe.symbol[of[i]].first)
	mlState := uint32(mle.symbol[ml[i]].first)
	for {
		s := seqs[i]
		bw.add(s.Literals-llBase[ll[i]], uint(llExtra[ll[i]]))
		bw.add(s.Length-mlBase[ml[i]], uint(mlExtra[ml[i]]))
		bw.add(values[i], uint(of[i]))
		if i == 0 {
			break
		}
		i--
		ofState = ofe.encode(&bw, ofState, of[i])
		mlState = mle.encode(&bw, mlState, ml[i])
		llState = lle.encode(&bw, llState, ll[i])
	}
	bw.add(mlState, mle.log)
	bw.add(ofState, ofe.log)
	bw.add(llState, lle.log)
	return bw.close()
}

// String returns the name of the value: "raw", "RLE" or "compressed",
// or "unknown" for a value that is none of the constants.
func (k BlockKind) String() string {
	names := [...]string{"raw", "RLE", "compressed"}
	if int(k) < len(names) {
		return names[k]
	}
	return "unknown"
}
