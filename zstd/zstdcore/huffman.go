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

// HuffmanTable decodes Huffman coded literals: the next 11 bits of a stream index
// an entry holding the length of a code (low byte) and its symbol. A code of fewer
// bits fills every entry that begins with it.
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
		e := uint16(sym)<<8 | uint16(int(log)+1-int(w))
		from := start[w]
		to := from + 1<<(w-1)
		run := t.t[from<<(maxHuffmanBits-log) : to<<(maxHuffmanBits-log)]
		for i := range run {
			run[i] = e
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

// huffmanShift brings the next code's bits to the bottom of a word.
const huffmanShift = 64 - maxHuffmanBits

// finish decodes out symbol by symbol and returns the unread bits.
func (t *HuffmanTable) finish(in []byte, n int, out []byte) int {
	i := 0
	// Five codes of at most 11 bits fit in the 57 one load gives.
	for ; i+5 <= len(out) && n > 0; i += 5 {
		v := load(in, n)
		p := out[i : i+5 : i+5]
		for k := range p {
			e := t.t[v>>huffmanShift]
			p[k] = byte(e >> 8)
			v <<= e & 63
			n -= int(e & 0xFF)
		}
	}
	for ; i < len(out); i++ {
		e := t.t[load(in, n)>>huffmanShift]
		out[i] = byte(e >> 8)
		n -= int(e & 0xFF)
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
	var n [4]int
	for i := range src {
		var r backReader
		if !r.init(src[i]) {
			return false
		}
		n[i] = r.n
	}
	var o [4][]byte
	o[0], o[1], o[2], o[3] = out[:seg], out[seg:2*seg], out[2*seg:3*seg], out[3*seg:]
	done := t.decodeWords(in, out, src, &n, seg)
	for i := range src {
		if t.finish(src[i], n[i], o[i][done:]) != 0 {
			return false
		}
	}
	return true
}

// decodeWords decodes the four streams side by side for as long as each has a
// whole word left, and returns the symbols each gave. left holds the unread bits
// of each stream and is brought up to date.
//
// A stream is held as the word it was loaded into, shifted past the bits used,
// with the word's lowest bit set beforehand: where that bit has got to is the
// number used, so a symbol costs no count of its own.
func (t *HuffmanTable) decodeWords(in, out []byte, src [4][]byte, left *[4]int, seg int) int {
	// Where each stream starts in in, and where its word does.
	l0 := 6
	l1 := l0 + len(src[0])
	l2 := l1 + len(src[1])
	l3 := l2 + len(src[2])
	p0 := l0 + (left[0]+7)>>3 - 8
	p1 := l1 + (left[1]+7)>>3 - 8
	p2 := l2 + (left[2]+7)>>3 - 8
	p3 := l3 + (left[3]+7)>>3 - 8
	if p0 < l0 || p1 < l1 || p2 < l2 || p3 < l3 {
		return 0
	}
	v0 := (binary.LittleEndian.Uint64(in[p0:]) | 1) << (uint(-left[0]) & 7)
	v1 := (binary.LittleEndian.Uint64(in[p1:]) | 1) << (uint(-left[1]) & 7)
	v2 := (binary.LittleEndian.Uint64(in[p2:]) | 1) << (uint(-left[2]) & 7)
	v3 := (binary.LittleEndian.Uint64(in[p3:]) | 1) << (uint(-left[3]) & 7)
	tab := &t.t
	// The last stream is the shortest.
	last := len(out) - 3*seg
	i := 0
	for i+5 <= last {
		q0 := (*[5]byte)(out[i:])
		q1 := (*[5]byte)(out[seg+i:])
		q2 := (*[5]byte)(out[2*seg+i:])
		q3 := (*[5]byte)(out[3*seg+i:])
		e0 := tab[v0>>huffmanShift]
		v0 <<= e0 & 63
		q0[0] = byte(e0 >> 8)
		e1 := tab[v1>>huffmanShift]
		v1 <<= e1 & 63
		q1[0] = byte(e1 >> 8)
		e2 := tab[v2>>huffmanShift]
		v2 <<= e2 & 63
		q2[0] = byte(e2 >> 8)
		e3 := tab[v3>>huffmanShift]
		v3 <<= e3 & 63
		q3[0] = byte(e3 >> 8)
		e0 = tab[v0>>huffmanShift]
		v0 <<= e0 & 63
		q0[1] = byte(e0 >> 8)
		e1 = tab[v1>>huffmanShift]
		v1 <<= e1 & 63
		q1[1] = byte(e1 >> 8)
		e2 = tab[v2>>huffmanShift]
		v2 <<= e2 & 63
		q2[1] = byte(e2 >> 8)
		e3 = tab[v3>>huffmanShift]
		v3 <<= e3 & 63
		q3[1] = byte(e3 >> 8)
		e0 = tab[v0>>huffmanShift]
		v0 <<= e0 & 63
		q0[2] = byte(e0 >> 8)
		e1 = tab[v1>>huffmanShift]
		v1 <<= e1 & 63
		q1[2] = byte(e1 >> 8)
		e2 = tab[v2>>huffmanShift]
		v2 <<= e2 & 63
		q2[2] = byte(e2 >> 8)
		e3 = tab[v3>>huffmanShift]
		v3 <<= e3 & 63
		q3[2] = byte(e3 >> 8)
		e0 = tab[v0>>huffmanShift]
		v0 <<= e0 & 63
		q0[3] = byte(e0 >> 8)
		e1 = tab[v1>>huffmanShift]
		v1 <<= e1 & 63
		q1[3] = byte(e1 >> 8)
		e2 = tab[v2>>huffmanShift]
		v2 <<= e2 & 63
		q2[3] = byte(e2 >> 8)
		e3 = tab[v3>>huffmanShift]
		v3 <<= e3 & 63
		q3[3] = byte(e3 >> 8)
		e0 = tab[v0>>huffmanShift]
		v0 <<= e0 & 63
		q0[4] = byte(e0 >> 8)
		e1 = tab[v1>>huffmanShift]
		v1 <<= e1 & 63
		q1[4] = byte(e1 >> 8)
		e2 = tab[v2>>huffmanShift]
		v2 <<= e2 & 63
		q2[4] = byte(e2 >> 8)
		e3 = tab[v3>>huffmanShift]
		v3 <<= e3 & 63
		q3[4] = byte(e3 >> 8)
		i += 5
		// The set bit is now as far up as bits have been used.
		u0, u1, u2, u3 := bits.TrailingZeros64(v0), bits.TrailingZeros64(v1), bits.TrailingZeros64(v2), bits.TrailingZeros64(v3)
		if p0-u0>>3 < l0 || p1-u1>>3 < l1 || p2-u2>>3 < l2 || p3-u3>>3 < l3 {
			break
		}
		p0, p1, p2, p3 = p0-u0>>3, p1-u1>>3, p2-u2>>3, p3-u3>>3
		v0 = (binary.LittleEndian.Uint64(in[p0:]) | 1) << (u0 & 7)
		v1 = (binary.LittleEndian.Uint64(in[p1:]) | 1) << (u1 & 7)
		v2 = (binary.LittleEndian.Uint64(in[p2:]) | 1) << (u2 & 7)
		v3 = (binary.LittleEndian.Uint64(in[p3:]) | 1) << (u3 & 7)
	}
	// Each word still holds the bits used since it was loaded.
	left[0] = (p0-l0+8)*8 - bits.TrailingZeros64(v0)
	left[1] = (p1-l1+8)*8 - bits.TrailingZeros64(v1)
	left[2] = (p2-l2+8)*8 - bits.TrailingZeros64(v2)
	left[3] = (p3-l3+8)*8 - bits.TrailingZeros64(v3)
	return i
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
