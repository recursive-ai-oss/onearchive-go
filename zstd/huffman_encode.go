package zstd

import (
	"encoding/binary"
	"slices"
)

// hufEncoder is the encoding side of a Huffman tree.
type hufEncoder struct {
	code  [256]uint16
	nb    [256]uint8 // 0: the symbol has no code
	depth uint       // the longest code
	last  int        // the highest symbol with a code
}

// build gives the symbols counted by count, at least two of them, codes of at
// most 11 bits.
func (h *hufEncoder) build(count *[256]uint32) {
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
		depth[i] = min(depth[i], maxHuffmanBits)
		kraft += 1 << (maxHuffmanBits - depth[i])
	}
	for kraft > 1<<maxHuffmanBits {
		best := -1
		for i := range n {
			if depth[i] < maxHuffmanBits && (best < 0 || depth[i] > depth[best]) {
				best = i
			}
		}
		depth[best]++
		kraft -= 1 << (maxHuffmanBits - depth[best])
	}
	for kraft < 1<<maxHuffmanBits {
		for i := n - 1; i >= 0; i-- {
			if gain := 1 << (maxHuffmanBits - depth[i]); gain <= 1<<maxHuffmanBits-kraft {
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
func (h *hufEncoder) assign() {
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
			start[w] += 1 << (w - 1)
		}
	}
}

// fromWeights makes h the tree a description gave, whose depth is depth.
func (h *hufEncoder) fromWeights(s *hufScratch, depth uint) {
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
func (h *hufEncoder) size(count *[256]uint32) (int, bool) {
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
func (h *hufEncoder) appendStream(dst, src []byte) []byte {
	at := len(dst)
	dst = slices.Grow(dst, len(src)*maxHuffmanBits/8+16)
	out := dst[at:cap(dst)]
	var acc uint64
	var n uint
	pos := 0
	i := len(src)
	for ; i%5 != 0; i-- {
		s := src[i-1]
		acc |= uint64(h.code[s]) << (n & 63)
		n += uint(h.nb[s])
	}
	for {
		binary.LittleEndian.PutUint64(out[pos:], acc)
		pos += int(n >> 3)
		acc >>= n & 56
		n &= 7
		if i == 0 {
			break
		}
		// Five codes of at most 11 bits fit beside the 7 bits held back.
		p := src[i-5 : i : i]
		i -= 5
		for k := 4; k >= 0; k-- {
			s := p[k]
			acc |= uint64(h.code[s]) << (n & 63)
			n += uint(h.nb[s])
		}
	}
	acc |= 1 << n
	out[pos] = byte(acc)
	return dst[:at+pos+1]
}

// hufWriter holds what writing a tree description needs.
type hufWriter struct {
	fse     fseEncoder
	weights [256]uint8
	scratch hufScratch
	buf     []byte
}

// appendTree appends the description of h (RFC 8878 4.2.1) in the smaller of
// its two forms. It reports false if neither can express it.
func (w *hufWriter) appendTree(dst []byte, h *hufEncoder) ([]byte, bool) {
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
