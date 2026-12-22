package deflate64

import fb "recursiveai.org/go/onearchive/internal/flatebits"

// The sizes of the format. The literal/length and distance alphabets and the
// block header are those of Deflate; package flate/flatecore writes its blocks
// when Block.Deflate64 is set.
const (
	WindowSize = 2 * fb.WindowSize // the farthest a match may reach back
	MinMatch   = 3
	MaxMatch   = 65538
)

// LengthCode returns the smallest length a literal/length symbol stands for and
// the number of extra bits that are added to it. Symbol 285 stands for 3 and 16
// extra bits. For a symbol outside 257 to 285 it returns 0, 0.
func LengthCode(symbol int) (base, extraBits int) {
	switch {
	case symbol < 257 || symbol > 285:
		return 0, 0
	case symbol == 285:
		return MinMatch, 16
	}
	return int(fb.LenBase[symbol-257]), int(fb.LenExtra[symbol-257])
}

// DistanceCode returns the smallest distance a distance symbol stands for and
// the number of extra bits that are added to it. For a symbol outside 0 to 31
// it returns 0, 0.
func DistanceCode(symbol int) (base, extraBits int) {
	if symbol < 0 || symbol >= fb.NumDist {
		return 0, 0
	}
	return int(fb.DstBase[symbol]), int(fb.DstExtra[symbol])
}

// LengthSymbol returns the literal/length symbol this library codes a match
// length with, 285 from a length of 258 up, or -1 for a length outside MinMatch
// to MaxMatch.
func LengthSymbol(length int) int {
	if length < MinMatch || length > MaxMatch {
		return -1
	}
	return 257 + int(fb.LengthSym[uint8(min(length-MinMatch, 255))])
}

// DistanceSymbol returns the distance symbol that codes a distance, or -1 for a
// distance outside 1 to WindowSize.
func DistanceSymbol(distance int) int {
	if distance < 1 || distance > WindowSize {
		return -1
	}
	return fb.DistSym(distance)
}
