package zstd

import (
	"encoding/binary"
	"math/bits"
	"slices"
)

// sequence is a run of literals followed by a match, with the true offset of
// the match; the block writer decides how the offset is written.
type sequence struct {
	lit, match, off uint32
}

// sequenceStore is what a match finder makes of a block.
type sequenceStore struct {
	seqs []sequence
	lits []byte // the literals of the sequences and those after the last one
}

func (s *sequenceStore) reset() { s.seqs, s.lits = s.seqs[:0], s.lits[:0] }

// add records a match of n bytes at distance off after the literals lit.
func (s *sequenceStore) add(lit []byte, off, n int) {
	s.lits = append(s.lits, lit...)
	s.seqs = append(s.seqs, sequence{uint32(len(lit)), uint32(n), uint32(off)})
}

// repeats holds the three recent offsets of RFC 8878 3.1.1.5.
type repeats [3]uint32

// code returns the offset value that stands for off after lit literals, and
// updates r as the decoder will.
func (r *repeats) code(off, lit uint32) uint32 {
	if lit != 0 {
		switch off {
		case r[0]:
			return 1
		case r[1]:
			r[0], r[1] = off, r[0]
			return 2
		case r[2]:
			r[0], r[1], r[2] = off, r[0], r[1]
			return 3
		}
	} else {
		switch off {
		case r[1]:
			r[0], r[1] = off, r[0]
			return 1
		case r[2]:
			r[0], r[1], r[2] = off, r[0], r[1]
			return 2
		case r[0] - 1:
			r[0], r[1], r[2] = off, r[0], r[1]
			return 3
		}
	}
	r[0], r[1], r[2] = off, r[0], r[1]
	return off + 3
}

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
	alphaLL = iota
	alphaOF
	alphaML
)

var alphabets = [3]struct {
	kind *seqKind
	norm []int16
	log  uint
}{{&llKind, llDefault[:], defaultLLLog}, {&ofKind, ofDefault[:], defaultOFLog}, {&mlKind, mlDefault[:], defaultMLLog}}

var predefinedEncoders = func() (e [3]fseEncoder) {
	e[alphaLL].build(llDefault[:], defaultLLLog)
	e[alphaOF].build(ofDefault[:], defaultOFLog)
	e[alphaML].build(mlDefault[:], defaultMLLog)
	return e
}()

// blockState is what a compressed block leaves behind for the next one: the
// repeat offsets and the tables that may be used again.
type blockState struct {
	rep    repeats
	huf    *hufEncoder    // nil: none yet
	tables [3]*fseEncoder // likewise
}

// blockWriter turns the sequences of a block into the content of a compressed
// block (RFC 8878 3.1.1.3).
type blockWriter struct {
	blockState
	next blockState // committed when the block is used

	store    sequenceStore
	codes    [3][]uint8
	values   []uint32 // the offset values
	hufStore [2]hufEncoder
	fseStore [3][2]fseEncoder
	fseTry   fseEncoder
	hufw     hufWriter
	streams  []byte
	desc     []byte
}

// reset prepares w for a frame.
func (w *blockWriter) reset(dict *Dictionary) {
	w.blockState = blockState{rep: repeats{1, 4, 8}}
	if dict != nil && dict.tables != nil {
		t := dict.tables
		w.rep = repeats(t.rep)
		w.huf = &t.hufEnc
		for i := range w.tables {
			w.tables[i] = &t.enc[i]
		}
	}
}

// compress appends the compressed block content for the sequences in w.store to
// dst. It reports false, leaving dst as it was, if the result would not be
// smaller than size, the length of the block.
func (w *blockWriter) compress(dst []byte, size int, rawLiterals bool) ([]byte, bool) {
	start := len(dst)
	w.next = w.blockState
	dst = w.literals(dst, rawLiterals)
	dst = w.sequences(dst)
	if len(dst)-start >= size {
		return dst[:start], false
	}
	return dst, true
}

// commit makes the block just compressed the one the next block follows.
func (w *blockWriter) commit() { w.blockState = w.next }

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

func (w *blockWriter) literals(dst []byte, raw bool) []byte {
	lits := w.store.lits
	n := len(lits)
	rawLits := func() []byte { return append(appendLiteralsHeader(dst, 0, n), lits...) }
	if raw || n < 8 {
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
	var tree *hufEncoder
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
		h.build(&count)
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
		jump := len(body)
		body = append(body, 0, 0, 0, 0, 0, 0)
		seg := (n + 3) / 4
		for i := range 4 {
			from := len(body)
			body = tree.appendStream(body, lits[i*seg:min(n, (i+1)*seg)])
			if i < 3 {
				binary.LittleEndian.PutUint16(body[jump+2*i:], uint16(len(body)-from))
			}
		}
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
func (w *blockWriter) table(dst []byte, a int) ([]byte, byte, *fseEncoder) {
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
	var enc *fseEncoder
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

func (w *blockWriter) sequences(dst []byte) []byte {
	seqs := w.store.seqs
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
		v := rep.code(s.off, s.lit)
		values[i] = v
		ll[i], of[i], ml[i] = llCode(s.lit), uint8(highBit(v)), mlCode(s.match-3)
	}
	w.next.rep = rep

	modes := len(dst)
	dst = append(dst, 0)
	var enc [3]*fseEncoder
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
		bw.add(s.lit-llBase[ll[i]], uint(llExtra[ll[i]]))
		bw.add(s.match-mlBase[ml[i]], uint(mlExtra[ml[i]]))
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

func highBit(v uint32) uint { return uint(bits.Len32(v) - 1) }
