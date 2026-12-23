package zstdcore

import (
	"cmp"
	"encoding/binary"
	"errors"
	"slices"
)

// HuffmanEncodingTable is the encoding side of a Huffman tree.
type HuffmanEncodingTable struct {
	pair  [256]uint32 // code<<8 | nb, for appendStream
	code  [256]uint16
	nb    [256]uint8 // 0: the symbol has no code
	depth uint       // the longest code
	last  int        // the highest symbol with a code
}

// build gives the symbols counted by count, at least two of them and no more
// than 1<<limit, codes of at most limit bits.
func (h *HuffmanEncodingTable) build(count *[256]uint32, limit uint8) {
	type leaf struct {
		n   uint32
		sym uint8
	}
	var leaves [256]leaf
	n := 0
	for s, c := range count {
		if c > 0 {
			leaves[n] = leaf{c, uint8(s)}
			n++
			h.last = s
		}
	}
	slices.SortFunc(leaves[:n], func(a, b leaf) int {
		if a.n != b.n {
			return int(int64(a.n) - int64(b.n))
		}
		return int(a.sym) - int(b.sym)
	})
	// Huffman's merge with two queues: the sorted leaves, and the inner nodes,
	// which are made in order of weight.
	var weight [511]uint32
	var parent [511]uint16
	for i := range n {
		weight[i] = leaves[i].n
	}
	leafAt, nodeAt := 0, n
	for made := n; made < 2*n-1; made++ {
		var sum uint32
		for range 2 {
			i := nodeAt
			if leafAt < n && (nodeAt >= made || weight[leafAt] <= weight[nodeAt]) {
				i = leafAt
				leafAt++
			} else {
				nodeAt++
			}
			parent[i] = uint16(made)
			sum += weight[i]
		}
		weight[made] = sum
	}
	var depth [511]uint8
	for i := 2*n - 3; i >= 0; i-- {
		depth[i] = depth[parent[i]] + 1
	}
	// Cut codes that are too long, lengthen others until the code space
	// suffices, then give what is left over to the most frequent symbols.
	kraft := 0
	for i := range n {
		depth[i] = min(depth[i], limit)
		kraft += 1 << (limit - depth[i])
	}
	for kraft > 1<<limit {
		best := -1
		for i := range n {
			if depth[i] < limit && (best < 0 || depth[i] > depth[best]) {
				best = i
			}
		}
		depth[best]++
		kraft -= 1 << (limit - depth[best])
	}
	for kraft < 1<<limit {
		for i := n - 1; i >= 0; i-- {
			if gain := 1 << (limit - depth[i]); gain <= 1<<limit-kraft {
				depth[i]--
				kraft += gain
				break
			}
		}
	}
	clear(h.nb[:])
	h.depth = 0
	for i := range n {
		h.nb[leaves[i].sym] = depth[i]
		h.depth = max(h.depth, uint(depth[i]))
	}
	h.assign()
}

// assign derives the codes from the lengths, in the order the decoder gives
// them out (RFC 8878 4.2.1.3).
func (h *HuffmanEncodingTable) assign() {
	var rank, start [maxHuffmanBits + 2]int
	for _, nb := range h.nb[:h.last+1] {
		if nb != 0 {
			rank[h.depth+1-uint(nb)]++
		}
	}
	at := 0
	for w := 1; w <= int(h.depth); w++ {
		start[w] = at
		at += rank[w] << (w - 1)
	}
	for s, nb := range h.nb[:h.last+1] {
		if nb != 0 {
			w := int(h.depth) + 1 - int(nb)
			h.code[s] = uint16(start[w] >> (w - 1))
			h.pair[s] = uint32(h.code[s])<<8 | uint32(nb)
			start[w] += 1 << (w - 1)
		}
	}
}

// fromWeights makes h the tree a description gave, whose depth is depth.
func (h *HuffmanEncodingTable) fromWeights(s *hufScratch, depth uint) {
	h.depth, h.last = depth, s.count-1
	for i, w := range s.weights[:s.count] {
		if w != 0 {
			h.nb[i] = uint8(depth) + 1 - w
		}
	}
	h.assign()
}

// size returns the bytes the symbols counted by count take, and whether h has a
// code for each of them.
func (h *HuffmanEncodingTable) size(count *[256]uint32) (int, bool) {
	total := 0
	for s, c := range count {
		if c == 0 {
			continue
		}
		if h.nb[s] == 0 {
			return 0, false
		}
		total += int(c) * int(h.nb[s])
	}
	return total/8 + 1, true
}

// appendStream appends the codes of src as one stream, the first symbol last,
// where the decoder starts.
func (h *HuffmanEncodingTable) appendStream(dst, src []byte) []byte {
	at := len(dst)
	dst = slices.Grow(dst, len(src)*maxHuffmanBits/8+16)
	out := dst[at:cap(dst)]
	var acc uint64
	var n uint
	pos := 0
	i := len(src)
	for ; i%5 != 0; i-- {
		e := h.pair[src[i-1]]
		acc |= uint64(e>>8) << (n & 63)
		n += uint(e & 0xFF)
	}
	for {
		binary.LittleEndian.PutUint64(out[pos:], acc)
		pos += int(n >> 3)
		acc >>= n & 56
		n &= 7
		if i < 5 {
			break
		}
		// Five codes of at most 11 bits fit beside the 7 bits held back. They
		// are written out one by one, for the compiler unrolls nothing.
		p := src[i-5 : i : i]
		i -= 5
		e4, e3, e2, e1, e0 := h.pair[p[4]], h.pair[p[3]], h.pair[p[2]], h.pair[p[1]], h.pair[p[0]]
		acc |= uint64(e4>>8) << (n & 63)
		n += uint(e4 & 0xFF)
		acc |= uint64(e3>>8) << (n & 63)
		n += uint(e3 & 0xFF)
		acc |= uint64(e2>>8) << (n & 63)
		n += uint(e2 & 0xFF)
		acc |= uint64(e1>>8) << (n & 63)
		n += uint(e1 & 0xFF)
		acc |= uint64(e0>>8) << (n & 63)
		n += uint(e0 & 0xFF)
	}
	acc |= 1 << n
	out[pos] = byte(acc)
	return dst[:at+pos+1]
}

// hufWriter holds what writing a tree description needs.
type hufWriter struct {
	fse     EncodingTable
	weights [256]uint8
	scratch hufScratch
	buf     []byte
}

// appendTree appends the description of h (RFC 8878 4.2.1) in the smaller of
// its two forms. It reports false if neither can express it.
func (w *hufWriter) appendTree(dst []byte, h *HuffmanEncodingTable) ([]byte, bool) {
	n := h.last // the last weight is not stored
	var count [maxHuffmanBits + 1]uint32
	for s := range n {
		v := uint8(0)
		if nb := h.nb[s]; nb != 0 {
			v = uint8(h.depth) + 1 - nb
		}
		w.weights[s] = v
		count[v]++
	}
	direct := 1 + (n+1)/2
	if n > 128 {
		direct = 1 << 30
	}
	if body, ok := w.compressWeights(n, &count); ok && len(body) < direct-1 {
		return append(append(dst, byte(len(body))), body...), true
	}
	if n > 128 {
		return dst, false
	}
	dst = append(dst, byte(127+n))
	for i := 0; i < n; i += 2 {
		b := w.weights[i] << 4
		if i+1 < n {
			b |= w.weights[i+1]
		}
		dst = append(dst, b)
	}
	return dst, true
}

// compressWeights codes the weights with FSE and two states taking turns, and
// checks the result by reading it back: not every list of weights ends where it
// should, for the decoder learns the number from the end of the stream.
func (w *hufWriter) compressWeights(n int, count *[maxHuffmanBits + 1]uint32) ([]byte, bool) {
	distinct := 0
	for _, c := range count {
		if c > 0 {
			distinct++
		}
	}
	if n < 3 || distinct < 2 {
		return nil, false
	}
	var norm [maxHuffmanBits + 1]int16
	log := tableLog(n, distinct, maxWeightLog)
	normalize(norm[:], count[:], uint32(n), log)
	w.fse.build(norm[:], log)
	bw := bitWriter{out: appendNorm(w.buf[:0], norm[:], log)}
	var state [2]uint32
	state[(n-1)&1] = uint32(w.fse.symbol[w.weights[n-1]].first)
	state[(n-2)&1] = uint32(w.fse.symbol[w.weights[n-2]].first)
	for i := n - 3; i >= 0; i-- {
		state[i&1] = w.fse.encode(&bw, state[i&1], w.weights[i])
	}
	bw.add(state[1], log)
	bw.add(state[0], log)
	body := bw.close()
	w.buf = body
	if len(body) >= 128 {
		return nil, false
	}
	got, err := w.scratch.readWeights(body)
	if err != nil || got != n || !slices.Equal(w.scratch.weights[:n], w.weights[:n]) {
		return nil, false
	}
	return body, true
}

// appendStreams4 appends the jump table and four streams of src, which is at
// least 4 bytes.
func (h *HuffmanEncodingTable) appendStreams4(dst, src []byte) []byte {
	n := len(src)
	jump := len(dst)
	dst = append(dst, 0, 0, 0, 0, 0, 0)
	seg := (n + 3) / 4
	for i := range 4 {
		from := len(dst)
		dst = h.appendStream(dst, src[i*seg:min(n, (i+1)*seg)])
		if i < 3 {
			binary.LittleEndian.PutUint16(dst[jump+2*i:], uint16(len(dst)-from))
		}
	}
	return dst
}

// Build gives the symbols histogram counts, which has up to 256 of them, codes
// of at most maxBits bits, 1 to 11, or 11 if maxBits is 0. At least two symbols
// must occur and no more than 1<<maxBits, and the counts add up to less than
// 1<<32. The code is complete, as the format requires.
func (h *HuffmanEncodingTable) Build(histogram []uint32, maxBits int) error {
	h.depth = 0
	clear(h.nb[:])
	if maxBits == 0 {
		maxBits = maxHuffmanBits
	}
	var count [256]uint32
	var total uint64
	distinct := 0
	for _, c := range histogram {
		total += uint64(c)
		if c != 0 {
			distinct++
		}
	}
	if len(histogram) > 256 || maxBits < 1 || maxBits > maxHuffmanBits || distinct < 2 || distinct > 1<<maxBits || total > 1<<32-1 {
		return errors.New("zstdcore: a histogram or code length limit that no Huffman code can be made of")
	}
	copy(count[:], histogram)
	h.build(&count, uint8(maxBits))
	// Below the format's limit, where the repair of an over-long Huffman code
	// loses the most, give the best code of the length instead. At 11 bits the
	// table is the one the encoder of package zstd uses.
	if maxBits < maxHuffmanBits {
		h.packageMerge(&count, maxBits)
	}
	return nil
}

// packageMerge gives the symbols the optimal code of at most limit bits.
func (h *HuffmanEncodingTable) packageMerge(count *[256]uint32, limit int) {
	var leaves []int // the symbols that occur, the rarest first
	for s, c := range count {
		if c > 0 {
			leaves = append(leaves, s)
		}
	}
	slices.SortStableFunc(leaves, func(a, b int) int { return cmp.Compare(count[a], count[b]) })
	// Each list merges the symbols with the pairs of the list before;
	// packaged records which of its items are pairs.
	packaged := make([][]bool, limit)
	var list []uint64
	for level := range limit {
		merged := make([]uint64, 0, len(leaves)+len(list)/2)
		for i, j := 0, 0; i < len(leaves) || j+1 < len(list); {
			if j+1 >= len(list) || i < len(leaves) && uint64(count[leaves[i]]) <= list[j]+list[j+1] {
				merged = append(merged, uint64(count[leaves[i]]))
				packaged[level] = append(packaged[level], false)
				i++
			} else {
				merged = append(merged, list[j]+list[j+1])
				packaged[level] = append(packaged[level], true)
				j += 2
			}
		}
		list = merged
	}
	// The first 2n-2 items of the last list are the code: a symbol's length is
	// the number of lists it is taken from.
	clear(h.nb[:])
	take := 2*len(leaves) - 2
	for level := limit - 1; level >= 0; level-- {
		pairs := 0
		for _, p := range packaged[level][:take] {
			if p {
				pairs++
			}
		}
		for _, s := range leaves[:take-pairs] {
			h.nb[s]++
		}
		take = 2 * pairs
	}
	h.depth = uint(slices.Max(h.nb[:]))
	h.assign()
}

// Lengths returns the code length of each of the 256 symbols, 0 for none.
func (h *HuffmanEncodingTable) Lengths() [256]uint8 { return h.nb }

// BitCount returns the length in bits of the codes of the symbols histogram
// counts, and reports false if one of them has no code.
func (h *HuffmanEncodingTable) BitCount(histogram []uint32) (int, bool) {
	total := 0
	for s, c := range histogram {
		if c == 0 {
			continue
		}
		if s > 255 || h.nb[s] == 0 {
			return 0, false
		}
		total += int(c) * int(h.nb[s])
	}
	return total, true
}

var errNoCode = errors.New("zstdcore: a symbol without a code")

func (h *HuffmanEncodingTable) covers(src []byte) bool {
	for _, s := range src {
		if h.nb[s] == 0 {
			return false
		}
	}
	return true
}

// AppendStream appends the codes of src as one Huffman coded stream (RFC 8878
// 4.2.2). It returns an error, and dst as it was, for a symbol without a code.
func (h *HuffmanEncodingTable) AppendStream(dst, src []byte) ([]byte, error) {
	if h.depth == 0 || !h.covers(src) {
		return dst, errNoCode
	}
	return h.appendStream(dst, src), nil
}

// AppendStreams4 appends the jump table and the four streams of src, as
// HuffmanTable.Decode4 reads them. src must split into four parts, which any
// length of 4, 6, 7, 8 and from 10 up does, and each of the first three streams
// must be shorter than 64 KiB.
func (h *HuffmanEncodingTable) AppendStreams4(dst, src []byte) ([]byte, error) {
	if h.depth == 0 || !h.covers(src) {
		return dst, errNoCode
	}
	if 3*((len(src)+3)/4) > len(src) || len(src) > 4*0xFFFF*8/maxHuffmanBits {
		return dst, errors.New("zstdcore: input that does not split into four streams")
	}
	return h.appendStreams4(dst, src), nil
}

// AppendDescription appends the tree description of h (RFC 8878 4.2.1) in the
// smaller of its two forms. It returns an error, and dst as it was, for an
// empty table, or a tree neither form can express, which needs a symbol above
// 128.
func (h *HuffmanEncodingTable) AppendDescription(dst []byte) ([]byte, error) {
	if h.depth != 0 {
		var w hufWriter
		if out, ok := w.appendTree(dst, h); ok {
			return out, nil
		}
	}
	return dst, errors.New("zstdcore: a Huffman tree that cannot be described")
}
