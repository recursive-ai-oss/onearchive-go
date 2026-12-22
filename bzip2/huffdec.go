package bzip2

// huffmanDecoder decodes one canonical code: codes of one length are
// consecutive in symbol order, and follow on from those one bit shorter.
type huffmanDecoder struct {
	// fast is indexed by the next fastBits bits: length<<9 | symbol, or 0 for
	// a longer code or none.
	fast   [1 << fastBits]uint16
	first  [maxCodeLen + 1]uint32 // first code of each length
	count  [maxCodeLen + 1]uint32 // codes of each length
	offset [maxCodeLen + 1]uint32 // index in symbols of the first
	symbol [maxSymbols]uint16     // symbols in code order
}

const fastBits = 10

// build makes the decoder for the code lengths, each 1 to maxCodeLen. It
// reports false if they ask for more codes than there are. A code that leaves
// some unassigned is accepted: meeting one is then the error.
func (h *huffmanDecoder) build(lengths []uint8) bool {
	h.count = [maxCodeLen + 1]uint32{}
	for _, l := range lengths {
		h.count[l]++
	}
	left := 1
	var code, index uint32
	var next [maxCodeLen + 1]uint32
	for l := 1; l <= maxCodeLen; l++ {
		left = left<<1 - int(h.count[l])
		if left < 0 {
			return false
		}
		code = (code + h.count[l-1]) << 1
		h.first[l] = code
		h.offset[l] = index
		next[l] = index
		index += h.count[l]
	}
	for s, l := range lengths {
		h.symbol[next[l]] = uint16(s)
		next[l]++
	}
	clear(h.fast[:])
	for l := 1; l <= fastBits; l++ {
		for i := range h.count[l] {
			e := uint16(l)<<9 | h.symbol[h.offset[l]+i]
			from := (h.first[l] + i) << (fastBits - l)
			run := h.fast[from : from+1<<(fastBits-l)]
			for j := range run {
				run[j] = e
			}
		}
	}
	return true
}

// long finds a code of more than fastBits bits at the top of acc. It returns
// length 0 if there is none.
func (h *huffmanDecoder) long(acc uint64) (symbol uint16, length uint) {
	for l := uint(fastBits + 1); l <= maxCodeLen; l++ {
		if d := uint32(acc>>(64-l)) - h.first[l]; d < h.count[l] {
			return h.symbol[h.offset[l]+d], l
		}
	}
	return 0, 0
}
