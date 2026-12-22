// Package flatebits holds what the Deflate decoder, the encoder and the public
// parts in flate/flatecore share: the constant tables of RFC 1951, the bit
// buffer, the decoding tables and the byte comparisons of the match finders.
package flatebits

import "math/bits"

// Sizes of the format.
const (
	WindowSize = 32 << 10
	MaxMatch   = 258
	MaxBits    = 15

	NumLit  = 288
	NumDist = 32
	NumCL   = 19
)

// RFC 1951 3.2.5. The last two distance codes are those of Deflate64 alone.
var (
	LenBase  = [29]uint16{3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258}
	LenExtra = [29]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0}
	DstBase  = [32]uint16{1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577, 32769, 49153}
	DstExtra = [32]uint8{0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14}
	// RFC 1951 3.2.7: the order of the code length code lengths.
	CLOrder = [19]uint8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}
)

// LengthSym is the length code, less 257, of a match length less 3.
var LengthSym = func() (t [256]uint8) {
	for c := range LenBase {
		for l := int(LenBase[c]); l < int(LenBase[c])+1<<LenExtra[c] && l <= MaxMatch; l++ {
			t[l-3] = uint8(c)
		}
	}
	return t
}()

// DistSym is the distance code of a distance from 1 to 32768.
func DistSym(dist int) int {
	d := uint32(dist - 1)
	if d < 4 {
		return int(d)
	}
	b := bits.Len32(d) - 2
	return 2*b + int(d>>(b&31))
}

// The code lengths of the fixed codes (RFC 1951 3.2.6).
var FixedLitLens, FixedDistLens = func() (l [NumLit]uint8, d [NumDist]uint8) {
	for i := range l {
		switch {
		case i < 144:
			l[i] = 8
		case i < 256:
			l[i] = 9
		case i < 280:
			l[i] = 7
		default:
			l[i] = 8
		}
	}
	for i := range d {
		d[i] = 5
	}
	return l, d
}()
