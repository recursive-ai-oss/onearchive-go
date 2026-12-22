package flatecore

import (
	"errors"
	"iter"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

// run is some literals followed by a match.
type run struct {
	lits         uint32
	length, dist uint16 // the length less 3, the distance less 1
}

// Block collects the literals and matches of one block, in order, and counts
// their symbols. The zero Block is empty and ready.
type Block struct {
	// Deflate64 makes the block one of Deflate64: matches of up to 65538 bytes
	// and 65536 back. Set it while the block is empty.
	Deflate64 bool

	runs     []run
	lits     []byte
	pending  uint32 // literals after the last match
	size     int
	litFreq  [NumLiteralLength]uint32
	distFreq [NumDistance]uint32
}

// Reset empties the block, keeping its memory and Deflate64.
func (b *Block) Reset() {
	b.runs, b.lits, b.pending, b.size = b.runs[:0], b.lits[:0], 0, 0
	clear(b.litFreq[:])
	clear(b.distFreq[:])
}

// AddLiteral adds one byte.
func (b *Block) AddLiteral(c byte) {
	b.lits = append(b.lits, c)
	b.litFreq[c]++
	b.pending++
	b.size++
}

// AddLiterals adds each byte of p as a literal. p is copied.
func (b *Block) AddLiterals(p []byte) {
	for _, c := range p {
		b.litFreq[c]++
	}
	b.lits = append(b.lits, p...)
	b.pending += uint32(len(p))
	b.size += len(p)
}

var errMatch = errors.New("flatecore: match length or distance out of range")

// AddMatch adds a repeat of length bytes that lie distance bytes back. It
// returns an error, and adds nothing, for a length outside 3 to 258 or a
// distance outside 1 to 32768 (65538 and 65536 for Deflate64). Whether that
// much data precedes the match is for the caller to know.
func (b *Block) AddMatch(length, distance int) error {
	farthest, longest := WindowSize, MaxMatch
	if b.Deflate64 {
		farthest, longest = maxWindow+1, maxLong
	}
	if length < MinMatch || length > longest || distance < 1 || distance > farthest {
		return errMatch
	}
	b.runs = append(b.runs, run{b.pending, uint16(length - 3), uint16(distance - 1)})
	b.litFreq[257+int(fb.LengthSym[uint8(min(length-3, 255))])]++
	b.distFreq[fb.DistSym(distance)]++
	b.pending = 0
	b.size += length
	return nil
}

// Len is the number of literals and matches held.
func (b *Block) Len() int { return len(b.lits) + len(b.runs) }

// Size is the number of bytes of data the block stands for.
func (b *Block) Size() int { return b.size }

// Token is a literal, with a Length of 0, or a match.
type Token struct {
	Literal          byte
	Length, Distance int
}

// All returns the literals and matches in order.
func (b *Block) All() iter.Seq[Token] {
	return func(yield func(Token) bool) {
		p := 0
		for _, r := range b.runs {
			for _, c := range b.lits[p : p+int(r.lits)] {
				if !yield(Token{Literal: c}) {
					return
				}
			}
			p += int(r.lits)
			if !yield(Token{Length: int(r.length) + 3, Distance: int(r.dist) + 1}) {
				return
			}
		}
		for _, c := range b.lits[p:] {
			if !yield(Token{Literal: c}) {
				return
			}
		}
	}
}

// Frequencies returns how often each symbol of the two alphabets occurs. The
// end of block symbol is not counted.
func (b *Block) Frequencies() (literalLength [NumLiteralLength]uint32, distance [NumDistance]uint32) {
	return b.litFreq, b.distFreq
}

// Splitter judges where a block should end: where the symbols added since it
// last looked are unlike those before. The zero value is ready.
type Splitter struct {
	// MinEntries is the fewest literals and matches a block may have, 1 or more:
	// 0 means 4096.
	MinEntries int
	// Threshold is how unlike the new symbols must be: the differences between
	// the shares of eleven classes of symbol, added up, in thousandths, from 0
	// (alike) to 2000 (nothing in common). 0 means 450; 2000 or more never
	// splits. A negative value here or in MinEntries is refused.
	Threshold int

	seen  [11]uint32 // symbol classes at the last look
	total uint32
}

// Reset forgets the block looked at.
func (s *Splitter) Reset() { s.seen, s.total = [11]uint32{}, 0 }

// ShouldSplit looks at a block that is being collected and reports whether it
// should end here. Call it every so often, say every 512 entries, with the same
// block. A true answer resets the splitter, for the next block; after emptying
// a block for another reason, call Reset. For a setting out of range the error
// matches fs.ErrInvalid.
func (s *Splitter) ShouldSplit(b *Block) (bool, error) {
	switch {
	case s.MinEntries < 0:
		return false, outOfRange("minimum entries", s.MinEntries)
	case s.Threshold < 0:
		return false, outOfRange("threshold", s.Threshold)
	}
	if b.Len() < orElse(s.MinEntries, 4096) {
		return false, nil
	}
	var now [11]uint32
	for c, f := range b.litFreq[:256] {
		now[c>>5] += f
	}
	for c, f := range b.litFreq[257:286] {
		switch {
		case c < 3:
			now[8] += f
		case c < 7:
			now[9] += f
		default:
			now[10] += f
		}
	}
	var total uint32
	grown := true
	for i, v := range now {
		total += v
		grown = grown && v >= s.seen[i]
	}
	// A block that has shrunk is another block.
	if old, fresh := uint64(s.total), uint64(total-s.total); grown && old > 0 && fresh > 0 {
		// The sum of the differences between the two shares of each class,
		// scaled by old*fresh; large counts are halved until that fits.
		shift := 0
		for total>>shift > 1<<26 {
			shift++
		}
		old, fresh = old>>shift, fresh>>shift
		var diff uint64
		for i, v := range now {
			x, y := uint64(s.seen[i]>>shift)*fresh, uint64((v-s.seen[i])>>shift)*old
			if x > y {
				diff += x - y
			} else {
				diff += y - x
			}
		}
		if diff*1000 > uint64(min(orElse(s.Threshold, 450), 2000))*old*fresh {
			s.Reset()
			return true, nil
		}
	}
	s.seen, s.total = now, total
	return false, nil
}
