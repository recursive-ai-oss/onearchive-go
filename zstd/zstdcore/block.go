package zstdcore

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

// Sequence is a run of literals followed by a match (RFC 8878 3.1.1.3.2): copy
// Literals bytes, then Length bytes from Distance back. Distance is the true
// distance; BlockWriter decides how it is written.
type Sequence struct {
	Literals, Length, Distance uint32
}

// Block collects the sequences and literals of one block, in order. The zero
// Block is empty and ready. MatchFinder.Find fills one, or a caller adds what
// its own parser chose.
type Block struct {
	seqs  []Sequence
	lits  []byte // the literals of the sequences and those after the last one
	taken int    // the literals the sequences have taken
}

// Reset empties the block, keeping its memory.
func (b *Block) Reset() { b.seqs, b.lits, b.taken = b.seqs[:0], b.lits[:0], 0 }

// AddLiterals adds the bytes of p, which is copied, as literals.
func (b *Block) AddLiterals(p []byte) { b.lits = append(b.lits, p...) }

var errMatch = errors.New("zstdcore: match length or distance out of range")

// AddMatch adds a repeat of length bytes that lie distance bytes back, after
// the literals added since the match before. It returns an error, and adds
// nothing, for a length outside 3 to MaxBlockSize or a distance outside 1 to
// 1<<31. Whether that much data precedes the match is for the caller to know.
func (b *Block) AddMatch(length, distance int) error {
	if length < 3 || length > MaxBlockSize || distance < 1 || uint(distance) > maxBlockDistance {
		return errMatch
	}
	b.seqs = append(b.seqs, Sequence{uint32(len(b.lits) - b.taken), uint32(length), uint32(distance)})
	b.taken = len(b.lits)
	return nil
}

// add is AddLiterals and AddMatch for a match finder, which knows its match to
// be in range.
func (b *Block) add(lit []byte, off, n int) {
	// A few literals are copied as sixteen bytes where both sides have the
	// room, which is quicker than a copy of their exact length.
	if k := len(b.lits); len(lit) <= 16 && cap(lit) >= 16 && cap(b.lits)-k >= 16 {
		to, from := b.lits[k:k+16], lit[:16]
		binary.LittleEndian.PutUint64(to, binary.LittleEndian.Uint64(from))
		binary.LittleEndian.PutUint64(to[8:], binary.LittleEndian.Uint64(from[8:]))
		b.lits = b.lits[:k+len(lit)]
	} else {
		b.lits = append(b.lits, lit...)
	}
	b.seqs = append(b.seqs, Sequence{uint32(len(lit)), uint32(n), uint32(off)})
	b.taken = len(b.lits)
}

// Sequences returns the sequences. The slice is valid until the block is
// changed.
func (b *Block) Sequences() []Sequence { return b.seqs }

// Literals returns the literals of all the sequences and those after the last
// match. The slice is valid until the block is changed.
func (b *Block) Literals() []byte { return b.lits }

// Size returns the bytes the block decodes to.
func (b *Block) Size() int {
	n := len(b.lits)
	for _, s := range b.seqs {
		n += int(s.Length)
	}
	return n
}

// maxBlockDistance is the farthest a Block's match may say.
const maxBlockDistance = 1 << 31

// Repeats holds the three recent distances that offset values 1 to 3 stand for
// (RFC 8878 3.1.1.5), the most recent first. A frame starts with
// InitialRepeats, or with those of its dictionary.
type Repeats [3]uint32

// InitialRepeats returns the distances a frame without a dictionary starts
// with: 1, 4 and 8.
func InitialRepeats() Repeats { return Repeats{1, 4, 8} }

// Code returns the offset value that stands for distance in a sequence of
// literals literals, a repeat code if one applies, and updates r as a decoder
// will. distance must be from 1 to 1<<31.
func (r *Repeats) Code(distance, literals uint32) uint32 {
	if literals != 0 {
		switch distance {
		case r[0]:
			return 1
		case r[1]:
			r[0], r[1] = distance, r[0]
			return 2
		case r[2]:
			r[0], r[1], r[2] = distance, r[0], r[1]
			return 3
		}
	} else {
		switch distance {
		case r[1]:
			r[0], r[1] = distance, r[0]
			return 1
		case r[2]:
			r[0], r[1], r[2] = distance, r[0], r[1]
			return 2
		case r[0] - 1:
			r[0], r[1], r[2] = distance, r[0], r[1]
			return 3
		}
	}
	r[0], r[1], r[2] = distance, r[0], r[1]
	return distance + 3
}

// Resolve returns the distance the offset value stands for in a sequence of
// literals literals, and updates r. It reports false, leaving r as it was, for
// a value that stands for no distance: 0, or a repeat that comes to 0.
func (r *Repeats) Resolve(value, literals uint32) (distance uint32, ok bool) {
	if value > 3 {
		r[0], r[1], r[2] = value-3, r[0], r[1]
		return value - 3, true
	}
	if value == 0 {
		return 0, false
	}
	i := value - 1
	if literals == 0 {
		i++
	}
	switch i {
	case 0:
		distance = r[0]
	case 1:
		distance = r[1]
		if distance != 0 {
			r[0], r[1] = distance, r[0]
		}
	case 2:
		distance = r[2]
		if distance != 0 {
			r[0], r[1], r[2] = distance, r[0], r[1]
		}
	default:
		if r[0] > 1 {
			distance = r[0] - 1
			r[0], r[1], r[2] = distance, r[0], r[1]
		}
	}
	return distance, distance != 0
}

// Alphabet is one of the three alphabets of the sequences section.
type Alphabet uint8

// The alphabets, in the order of their tables in a block.
const (
	LiteralsLengthAlphabet Alphabet = iota
	OffsetAlphabet
	MatchLengthAlphabet
)

// MaxSymbol returns the highest symbol of a, or -1 if a is not an alphabet.
func (a Alphabet) MaxSymbol() int {
	if a > MatchLengthAlphabet {
		return -1
	}
	return alphabets[a].kind.maxSymbol
}

// MaxAccuracy returns the largest accuracy log a table of a may have, or 0 if a
// is not an alphabet.
func (a Alphabet) MaxAccuracy() int {
	if a > MatchLengthAlphabet {
		return 0
	}
	return int(alphabets[a].kind.maxLog)
}

// DefaultCounts returns the predefined distribution of a (RFC 8878
// 3.1.1.3.2.2) as a new slice, with its accuracy log; nil and 0 if a is not an
// alphabet.
func DefaultCounts(a Alphabet) (counts []int16, accuracy int) {
	if a > MatchLengthAlphabet {
		return nil, 0
	}
	return append([]int16(nil), alphabets[a].norm...), int(alphabets[a].log)
}

// LiteralsLengthCode returns the smallest literals length of a symbol and the
// number of extra bits added to it (RFC 8878 3.1.1.3.2.1.1); 0, 0 for a symbol
// outside the alphabet. Offset symbol n needs no such table: its values are
// 1<<n plus n extra bits.
func LiteralsLengthCode(symbol int) (base, extraBits int) {
	if symbol < 0 || symbol > maxLLCode {
		return 0, 0
	}
	return int(llBase[symbol]), int(llExtra[symbol])
}

// MatchLengthCode is LiteralsLengthCode for match lengths.
func MatchLengthCode(symbol int) (base, extraBits int) {
	if symbol < 0 || symbol > maxMLCode {
		return 0, 0
	}
	return int(mlBase[symbol]), int(mlExtra[symbol])
}

// LiteralsLengthSymbol returns the symbol of a literals length of 0 to
// MaxBlockSize-1, or -1 for a length outside that.
func LiteralsLengthSymbol(n int) int {
	if n < 0 || n >= MaxBlockSize {
		return -1
	}
	return int(llCode(uint32(n)))
}

// MatchLengthSymbol returns the symbol of a match length of 3 to MaxBlockSize,
// or -1 for a length outside that.
func MatchLengthSymbol(length int) int {
	if length < 3 || length > MaxBlockSize {
		return -1
	}
	return int(mlCode(uint32(length - 3)))
}

func highBit(v uint32) uint { return uint(bits.Len32(v) - 1) }

// String returns the name of the value: "literals length", "offset" or "match length",
// or "unknown" for a value that is none of the constants.
func (a Alphabet) String() string {
	names := [...]string{"literals length", "offset", "match length"}
	if int(a) < len(names) {
		return names[a]
	}
	return "unknown"
}
