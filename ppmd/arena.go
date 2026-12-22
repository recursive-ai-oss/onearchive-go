// Memory layout, tables and escape estimators common to both variants, from
// Ppmd.h of the LZMA SDK (Igor Pavlov) and from SubAlloc.hpp and Model.cpp of
// PPMd var.I rev. 1 (Dmitry Shkarin). All public domain.

package ppmd

import "encoding/binary"

// Both variants keep their model in one block of Params.Memory bytes. The lower
// eighth first holds the text coded so far, the rest 12-byte units. A unit is a
// context or two symbol states. References are offsets into the block, and zero
// is "none". The layout is part of the format: when the block fills, the model
// is restarted or pruned, so encoder and decoder must allocate identically.
//
// A context is 12 bytes:
//
//	0  variant H: number of symbols (16 bits). Variant I: number of symbols
//	   less one, then a byte of flags.
//	2  sum of the frequencies; with one symbol, that symbol's state instead,
//	   which runs on to byte 8
//	4  reference to the states
//	8  reference to the suffix context, the one a byte shorter
//
// A state is 6 bytes: symbol, frequency, and a 32-bit successor, which refers
// either into the text or to the context a byte longer.

const (
	unitSize  = 12
	stateSize = 6
	// numClasses is how many block sizes, in units, the allocator has.
	numClasses = 38
	maxFreq    = 124
	periodBits = 7
	interval   = 1 << 7
	binScale   = 1 << 14
)

// unitsOf is the size of each class; classOf[n-1] is the smallest class that
// holds n units.
var unitsOf, classOf = func() (units [numClasses]uint8, class [128]uint8) {
	n := 0
	for i := range units {
		for range min(i/4+1, 4) {
			class[n] = uint8(i)
			n++
		}
		units[i] = uint8(n)
	}
	return units, class
}()

func unitBytes(class int) uint32 { return uint32(unitsOf[class]) * unitSize }

// escapeOf estimates the first escape frequency of a context from the
// probability its single symbol had.
var escapeOf = [16]uint8{25, 14, 9, 7, 5, 5, 4, 4, 4, 3, 3, 3, 2, 2, 2, 2}

var initBinEsc = [8]uint16{0x3CDD, 0x1F3F, 0x59BF, 0x48F3, 0x64A1, 0x5ABC, 0x6632, 0x6051}

// binIndex is the part of a binary context's probability index that depends on
// the number of symbols of its suffix, given less one.
var binIndex = func() (t [256]uint8) {
	t[1] = 2
	for i := 2; i < 256; i++ {
		if i < 11 {
			t[i] = 4
		} else {
			t[i] = 6
		}
	}
	return t
}()

func meanOf(prob uint16) uint16 { return uint16((uint32(prob) + 1<<(periodBits-2)) >> periodBits) }

// see is an adaptive estimate of the escape frequency of a context in which
// some symbols are already excluded.
type see struct {
	sum          uint16
	shift, count uint8
}

// mean takes the current estimate out of the sum and returns it, at least 1.
func (s *see) mean() uint32 {
	r := s.sum >> s.shift
	s.sum -= r
	return uint32(max(r, 1))
}

// update slows the adaptation after a symbol was found.
func (s *see) update() {
	if s.shift < periodBits {
		s.count--
		if s.count == 0 {
			s.sum <<= 1
			s.count = 3 << s.shift
			s.shift++
		}
	}
}

type block []byte

func (m block) u16(r uint32) uint16        { return binary.LittleEndian.Uint16(m[r:]) }
func (m block) u32(r uint32) uint32        { return binary.LittleEndian.Uint32(m[r:]) }
func (m block) put16(r uint32, v uint16)   { binary.LittleEndian.PutUint16(m[r:], v) }
func (m block) put32(r uint32, v uint32)   { binary.LittleEndian.PutUint32(m[r:], v) }
func (m block) succ(s uint32) uint32       { return m.u32(s + 2) }
func (m block) setSucc(s uint32, v uint32) { m.put32(s+2, v) }

// move copies n bytes from src to dst.
func (m block) move(dst, src, n uint32) { copy(m[dst:dst+n], m[src:src+n]) }

// swap exchanges two states.
func (m block) swap(a, b uint32) {
	x, y := (*[stateSize]byte)(m[a:]), (*[stateSize]byte)(m[b:])
	*x, *y = *y, *x
}
