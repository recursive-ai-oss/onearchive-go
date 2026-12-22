package zstdcore

import (
	"encoding/binary"
	"math/bits"
)

const (
	maxHuffmanBits  = 11 // RFC 8878 4.2.1
	maxWeightLog    = 6  // RFC 8878 4.2.1.2
	maxHuffmanCount = 256
)

// HuffmanTable decodes Huffman coded literals: the next log bits of a stream index
// an entry holding the symbol (low byte) and the length of its code.
type HuffmanTable struct {
	log uint
	t   [1 << maxHuffmanBits]uint16
}

// hufScratch holds what reading a tree description needs.
type hufScratch struct {
	weights [maxHuffmanCount]uint8
	norm    [maxHuffmanBits + 1]int16
	symbols [1 << maxWeightLog]uint8
	next    [maxHuffmanBits + 1]uint16
	count   int // the symbols of the tree last read
}

// readTree reads a Huffman tree description (RFC 8878 4.2.1) from the start of
// in, builds t and returns the bytes used. t is unchanged on an error only if
// the error is found before the table is filled, so a caller discards it.
func (t *HuffmanTable) readTree(in []byte, s *hufScratch) (int, error) {
	if len(in) == 0 {
		return 0, corrupt(0, "a Huffman tree description")
	}
	head := int(in[0])
	var count, used int
	if head >= 128 {
		count = head - 127
		used = 1 + (count+1)/2
		if used > len(in) {
			return 0, corrupt(len(in), "the rest of a Huffman tree description")
		}
		for i := range count {
			b := in[1+i/2]
			if i&1 == 0 {
				b >>= 4
			}
			s.weights[i] = b & 15
		}
	} else {
		used = 1 + head
		if used > len(in) {
			return 0, corrupt(len(in), "the rest of a Huffman tree description")
		}
		var err error
		if count, err = s.readWeights(in[1:used]); err != nil {
			return 0, shift(err, 1)
		}
	}

	if err := t.fromWeights(s, count); err != nil {
		return 0, err
	}
	return used, nil
}

// fromWeights builds t from the first count weights of s, adding the last one,
// which is not stored.
func (t *HuffmanTable) fromWeights(s *hufScratch, count int) error {
	var rank [maxHuffmanBits + 2]int
	total := 0
	for _, w := range s.weights[:count] {
		if w > maxHuffmanBits {
			return corrupt(0, "Huffman weights of at most 11")
		}
		rank[w]++
		total += 1 << w >> 1
	}
	if total == 0 {
		return corrupt(0, "a Huffman tree with at least two symbols")
	}
	// The last weight is not stored: it completes the next power of two.
	log := uint(bits.Len(uint(total)))
	rest := 1<<log - total
	if log > maxHuffmanBits || rest&(rest-1) != 0 || count >= maxHuffmanCount {
		return corrupt(0, "Huffman weights that complete a tree of at most 11 bits")
	}
	last := bits.Len(uint(rest))
	s.weights[count] = uint8(last)
	rank[last]++
	count++
	s.count = count
	if rank[1] == 0 {
		return corrupt(0, "a Huffman tree with a symbol of weight 1")
	}

	// Codes are given out in order of weight, then of symbol (RFC 8878 4.2.1.3).
	var start [maxHuffmanBits + 2]int
	at := 0
	for w := 1; w <= int(log); w++ {
		start[w] = at
		at += rank[w] << (w - 1)
	}
	t.log = log
	for sym, w := range s.weights[:count] {
		if w == 0 {
			continue
		}
		e := uint16(sym) | uint16(int(log)+1-int(w))<<8
		from := start[w]
		to := from + 1<<(w-1)
		for i := range t.t[from:to] {
			t.t[from+i] = e
		}
		start[w] = to
	}
	return nil
}

// readWeights decodes FSE compressed weights: two states share one table and
// take turns until an update asks for more bits than the stream has (RFC 8878
// 4.2.1.2).
func (s *hufScratch) readWeights(in []byte) (int, error) {
	log, _, used, err := readNorm(in, s.norm[:], maxWeightLog)
	if err != nil {
		return 0, err
	}
	var r backReader
	if !r.init(in[used:]) {
		return 0, corrupt(used, "a bitstream of Huffman weights")
	}
	size := 1 << log
	spread(s.symbols[:size], s.next[:], s.norm[:])
	var table [1 << maxWeightLog]struct {
		sym, nb, base uint8
	}
	for i, sym := range s.symbols[:size] {
		x := s.next[sym]
		s.next[sym]++
		nb := log - uint(bits.Len16(x)-1)
		table[i].sym, table[i].nb, table[i].base = sym, uint8(nb), uint8(int(x)<<nb-size)
	}
	state := [2]uint32{r.read(log), r.read(log)}
	if r.n < 0 {
		return 0, corrupt(len(in), "the initial states of the Huffman weights")
	}
	count := 0
	for i := 0; ; i ^= 1 {
		if count > maxHuffmanCount-3 {
			return 0, corrupt(len(in), "at most 255 Huffman weights")
		}
		e := table[state[i]&(1<<maxWeightLog-1)]
		s.weights[count] = e.sym
		count++
		state[i] = uint32(e.base) + r.read(uint(e.nb))
		if r.n < 0 {
			s.weights[count] = table[state[i^1]&(1<<maxWeightLog-1)].sym
			return count + 1, nil
		}
	}
}

// decode fills out from one Huffman coded stream, which must end exactly with
// its last symbol.
func (t *HuffmanTable) decode(in, out []byte) bool {
	var r backReader
	if !r.init(in) {
		return false
	}
	return t.finish(in, r.n, out) == 0
}

// finish decodes out symbol by symbol and returns the unread bits.
func (t *HuffmanTable) finish(in []byte, n int, out []byte) int {
	shift := (64 - t.log) & 63
	i := 0
	// Five codes of at most 11 bits fit in the 57 one load gives.
	for ; i+5 <= len(out) && n > 0; i += 5 {
		v := load(in, n)
		p := out[i : i+5 : i+5]
		for k := range p {
			e := t.t[(v>>shift)&(1<<maxHuffmanBits-1)]
			p[k] = byte(e)
			v <<= (e >> 8) & 63
			n -= int(e >> 8)
		}
	}
	for ; i < len(out); i++ {
		e := t.t[(load(in, n)>>shift)&(1<<maxHuffmanBits-1)]
		out[i] = byte(e)
		n -= int(e >> 8)
	}
	return n
}

// decode4 fills out from the four streams that follow a jump table (RFC 8878
// 3.1.1.3.1.6).
func (t *HuffmanTable) decode4(in, out []byte) bool {
	if len(in) < 10 {
		return false
	}
	var src [4][]byte
	rest := in[6:]
	for i := range 3 {
		n := int(binary.LittleEndian.Uint16(in[2*i:]))
		if n > len(rest) {
			return false
		}
		src[i], rest = rest[:n], rest[n:]
	}
	src[3] = rest
	seg := (len(out) + 3) / 4
	if 3*seg > len(out) {
		return false
	}
	var r [4]backReader
	for i := range r {
		if !r[i].init(src[i]) {
			return false
		}
	}
	o0, o1, o2, o3 := out[:seg], out[seg:2*seg], out[2*seg:3*seg], out[3*seg:]
	n0, n1, n2, n3 := r[0].n, r[1].n, r[2].n, r[3].n
	shift := (64 - t.log) & 63
	i := 0
	for ; i+5 <= len(o3) && i+5 <= len(o0) && i+5 <= len(o1) && i+5 <= len(o2) &&
		n0 >= 56 && n1 >= 56 && n2 >= 56 && n3 >= 56; i += 5 {
		v0 := load(src[0], n0)
		v1 := load(src[1], n1)
		v2 := load(src[2], n2)
		v3 := load(src[3], n3)
		p0, p1, p2, p3 := o0[i:i+5:i+5], o1[i:i+5:i+5], o2[i:i+5:i+5], o3[i:i+5:i+5]
		for k := range 5 {
			e0 := t.t[(v0>>shift)&(1<<maxHuffmanBits-1)]
			e1 := t.t[(v1>>shift)&(1<<maxHuffmanBits-1)]
			e2 := t.t[(v2>>shift)&(1<<maxHuffmanBits-1)]
			e3 := t.t[(v3>>shift)&(1<<maxHuffmanBits-1)]
			p0[k], p1[k], p2[k], p3[k] = byte(e0), byte(e1), byte(e2), byte(e3)
			v0 <<= (e0 >> 8) & 63
			v1 <<= (e1 >> 8) & 63
			v2 <<= (e2 >> 8) & 63
			v3 <<= (e3 >> 8) & 63
			n0 -= int(e0 >> 8)
			n1 -= int(e1 >> 8)
			n2 -= int(e2 >> 8)
			n3 -= int(e3 >> 8)
		}
	}
	return t.finish(src[0], n0, o0[i:]) == 0 && t.finish(src[1], n1, o1[i:]) == 0 &&
		t.finish(src[2], n2, o2[i:]) == 0 && t.finish(src[3], n3, o3[i:]) == 0
}

// ReadDescription builds the table from the tree description at the start of in
// (RFC 8878 4.2.1) and returns the bytes it takes.
func (t *HuffmanTable) ReadDescription(in []byte) (int, error) {
	var s hufScratch
	n, err := t.readTree(in, &s)
	if err != nil {
		t.log = 0
		return 0, err
	}
	return n, nil
}

// Build makes the table from the weights of the symbols from 0 up, as a tree
// description holds them: at most 255, each 0 to 11, without that of the last
// symbol, which follows from the others (RFC 8878 4.2.1.3).
func (t *HuffmanTable) Build(weights []uint8) error {
	t.log = 0
	if len(weights) >= maxHuffmanCount {
		return corrupt(0, "at most 255 Huffman weights")
	}
	var s hufScratch
	copy(s.weights[:], weights)
	return t.fromWeights(&s, len(weights))
}

// MaxBits returns the length of the longest code, 0 for an empty table.
func (t *HuffmanTable) MaxBits() int { return int(t.log) }

// Decode fills dst from one Huffman coded stream, which must end exactly with
// the last symbol of dst.
func (t *HuffmanTable) Decode(dst, stream []byte) error {
	if t.log == 0 || !t.decode(stream, dst) {
		return corrupt(0, "a Huffman stream that ends with its last symbol")
	}
	return nil
}

// Decode4 fills dst from the four streams that follow their jump table (RFC
// 8878 3.1.1.3.1.6): each of the first three holds (len(dst)+3)/4 symbols and
// the last the rest.
func (t *HuffmanTable) Decode4(dst, streams []byte) error {
	if t.log == 0 || !t.decode4(streams, dst) {
		return corrupt(0, "four Huffman streams that end with their last symbols")
	}
	return nil
}
