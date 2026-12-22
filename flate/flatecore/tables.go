package flatecore

import fb "recursiveai.org/go/onearchive/internal/flatebits"

// The sizes and limits of the format (RFC 1951 3.2).
const (
	WindowSize    = fb.WindowSize // the farthest a match may reach back
	MinMatch      = 3
	MaxMatch      = fb.MaxMatch
	MaxCodeLength = fb.MaxBits // the longest Huffman code
	EndOfBlock    = 256        // the literal/length symbol that ends a block

	// The sizes of the three alphabets. Literal/length symbols 286 and 287 and
	// distance symbols 30 and 31 take part in the codes but may not be used;
	// Deflate64 uses 30 and 31.
	NumLiteralLength = fb.NumLit
	NumDistance      = fb.NumDist
	NumCodeLength    = fb.NumCL
)

// LengthCode returns the smallest length a literal/length symbol stands for and
// the number of extra bits that are added to it (RFC 1951 3.2.5). For a symbol
// outside 257 to 285 it returns 0, 0.
func LengthCode(symbol int) (base, extraBits int) {
	if symbol < 257 || symbol > 285 {
		return 0, 0
	}
	return int(fb.LenBase[symbol-257]), int(fb.LenExtra[symbol-257])
}

// DistanceCode returns the smallest distance a distance symbol stands for and
// the number of extra bits that are added to it. For a symbol outside 0 to 29
// it returns 0, 0.
func DistanceCode(symbol int) (base, extraBits int) {
	if symbol < 0 || symbol > 29 {
		return 0, 0
	}
	return int(fb.DstBase[symbol]), int(fb.DstExtra[symbol])
}

// LengthSymbol returns the literal/length symbol that codes a match length, or
// -1 for a length outside MinMatch to MaxMatch.
func LengthSymbol(length int) int {
	if length < MinMatch || length > MaxMatch {
		return -1
	}
	return 257 + int(fb.LengthSym[uint8(length-MinMatch)])
}

// DistanceSymbol returns the distance symbol that codes a distance, or -1 for a
// distance outside 1 to WindowSize.
func DistanceSymbol(distance int) int {
	if distance < 1 || distance > WindowSize {
		return -1
	}
	return fb.DistSym(distance)
}

// CodeLengthOrder returns the order in which a dynamic block header gives the
// code lengths of the code length alphabet (RFC 1951 3.2.7).
func CodeLengthOrder() [NumCodeLength]uint8 { return fb.CLOrder }

// FixedLengths returns the code lengths of the fixed codes (RFC 1951 3.2.6).
func FixedLengths() (literalLength [NumLiteralLength]uint8, distance [NumDistance]uint8) {
	return fb.FixedLitLens, fb.FixedDistLens
}
