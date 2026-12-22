package brotli

import _ "embed" // the static dictionary

//go:generate go run gen_tables.go rfc7932.txt

// dictionary is the static dictionary of RFC 7932 Appendix A: the words of each
// length from 4 to 24, one length after another.
//
//go:embed dictionary.bin
var dictionary string

const (
	minWordLength = 4
	maxWordLength = 24
	numTransforms = 121
	// maxTransformed bounds a transformed word: the longest prefix and suffix
	// around the longest word fit with room to spare.
	maxTransformed = 48
)

// wordBits is NDBITS of RFC 7932 section 8: there are 1<<wordBits[n] words of
// length n.
var wordBits = [maxWordLength + 1]uint8{0, 0, 0, 0, 10, 10, 11, 11, 10, 10, 10, 10, 10, 9, 9, 8, 7, 7, 8, 7, 7, 6, 6, 5, 5}

// wordOffset is DOFFSET: where the words of each length start.
var wordOffset = func() (o [maxWordLength + 1]int) {
	for n := minWordLength; n < maxWordLength; n++ {
		o[n+1] = o[n] + n<<wordBits[n]
	}
	return
}()

// The elementary transforms of RFC 7932 section 8.
const (
	kindIdentity = iota
	kindFermentFirst
	kindFermentAll
	kindOmitFirst1                      // to kindOmitFirst1+8
	kindOmitLast1  = kindOmitFirst1 + 9 // to kindOmitLast1+8
)

type transform struct {
	prefix string
	kind   uint8
	suffix string
}

// appendTransform appends transformation id of the word to dst.
func appendTransform(dst []byte, word string, id int) []byte {
	t := &transforms[id]
	dst = append(dst, t.prefix...)
	switch k := int(t.kind); {
	case k >= kindOmitLast1:
		dst = append(dst, word[:max(len(word)-(k-kindOmitLast1+1), 0)]...)
	case k >= kindOmitFirst1:
		dst = append(dst, word[min(k-kindOmitFirst1+1, len(word)):]...)
	default:
		at := len(dst)
		dst = append(dst, word...)
		if k == kindFermentFirst {
			ferment(dst[at:], 0)
		} else if k == kindFermentAll {
			for i := 0; i < len(word); {
				i += ferment(dst[at:], i)
			}
		}
	}
	return append(dst, t.suffix...)
}

// ferment changes the case of the UTF-8 character at pos, as the Ferment
// function of section 8 does, and returns its length.
func ferment(w []byte, pos int) int {
	switch c := w[pos]; {
	case c < 192:
		if c >= 'a' && c <= 'z' {
			w[pos] ^= 32
		}
		return 1
	case c < 224:
		if pos+1 < len(w) {
			w[pos+1] ^= 32
		}
		return 2
	default:
		if pos+2 < len(w) {
			w[pos+2] ^= 5
		}
		return 3
	}
}
