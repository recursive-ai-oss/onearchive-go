package brotlibits

import _ "embed" // the static dictionary

//go:generate go run gen_tables.go rfc7932.txt

// Dictionary is the static dictionary of RFC 7932 Appendix A: the words of each
// length from 4 to 24, one length after another.
//
//go:embed dictionary.bin
var Dictionary string

const (
	MinWordLength = 4
	MaxWordLength = 24
	NumTransforms = 121
	// MaxTransformed bounds a transformed word: the longest prefix and suffix
	// around the longest word fit with room to spare.
	MaxTransformed = 48
)

// WordBits is NDBITS of RFC 7932 section 8: there are 1<<WordBits[n] words of
// length n.
var WordBits = [MaxWordLength + 1]uint8{0, 0, 0, 0, 10, 10, 11, 11, 10, 10, 10, 10, 10, 9, 9, 8, 7, 7, 8, 7, 7, 6, 6, 5, 5}

// WordOffset is DOFFSET: where the words of each length start.
var WordOffset = func() (o [MaxWordLength + 1]int) {
	for n := MinWordLength; n < MaxWordLength; n++ {
		o[n+1] = o[n] + n<<WordBits[n]
	}
	return
}()

// The elementary transforms of RFC 7932 section 8.
const (
	KindIdentity = iota
	KindFermentFirst
	KindFermentAll
	KindOmitFirst1                      // to KindOmitFirst1+8
	KindOmitLast1  = KindOmitFirst1 + 9 // to KindOmitLast1+8
)

// Transform is a word transformation of Appendix B.
type Transform struct {
	Prefix string
	Kind   uint8
	Suffix string
}

// AppendTransform appends transformation id of the word to dst.
func AppendTransform(dst []byte, word string, id int) []byte {
	t := &Transforms[id]
	dst = append(dst, t.Prefix...)
	switch k := int(t.Kind); {
	case k >= KindOmitLast1:
		dst = append(dst, word[:max(len(word)-(k-KindOmitLast1+1), 0)]...)
	case k >= KindOmitFirst1:
		dst = append(dst, word[min(k-KindOmitFirst1+1, len(word)):]...)
	default:
		at := len(dst)
		dst = append(dst, word...)
		if k == KindFermentFirst && len(word) > 0 {
			ferment(dst[at:], 0)
		} else if k == KindFermentAll {
			for i := 0; i < len(word); {
				i += ferment(dst[at:], i)
			}
		}
	}
	return append(dst, t.Suffix...)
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
