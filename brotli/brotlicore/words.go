package brotlicore

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// The shape of the static dictionary (RFC 7932 8).
const (
	MinWordLength = brotlibits.MinWordLength
	MaxWordLength = brotlibits.MaxWordLength
	NumTransforms = brotlibits.NumTransforms
	// MaxTransformedLength is the most bytes a transformation of a dictionary
	// word can have.
	MaxTransformedLength = 37
)

// Dictionary returns the static dictionary of RFC 7932 Appendix A: the words of
// each length from MinWordLength to MaxWordLength, one length after another.
func Dictionary() string { return brotlibits.Dictionary }

// WordBits returns the number of bits that index the words of a length: there
// are 1<<WordBits(length) of them. It is 0 for a length that has no words.
func WordBits(length int) int {
	if length < MinWordLength || length > MaxWordLength {
		return 0
	}
	return int(brotlibits.WordBits[length])
}

// Word returns the dictionary word of a length and an index among the words of
// that length. It returns an error if there is no such word.
func Word(length, index int) (string, error) {
	if n := WordBits(length); n == 0 || index < 0 || index >= 1<<n {
		return "", errors.New("brotlicore: no such dictionary word")
	}
	at := brotlibits.WordOffset[length] + index*length
	return brotlibits.Dictionary[at : at+length], nil
}

// TransformKind is the elementary transformation of a [Transform].
type TransformKind uint8

// The elementary transformations of RFC 7932 section 8. Ferment changes the
// case of a UTF-8 character; the omissions drop Transform.Omit bytes.
const (
	Identity TransformKind = iota
	FermentFirst
	FermentAll
	OmitFirst
	OmitLast
)

// Transform is one of the word transformations of RFC 7932 Appendix B: the
// prefix, the word changed as Kind says, then the suffix.
type Transform struct {
	Prefix string
	Kind   TransformKind
	Omit   int // 1 to 9 for OmitFirst and OmitLast, otherwise 0
	Suffix string
}

var errTransform = errors.New("brotlicore: a transform is numbered from 0 to 120")

// LookupTransform returns transformation id, from 0 to NumTransforms-1.
func LookupTransform(id int) (Transform, error) {
	if id < 0 || id >= NumTransforms {
		return Transform{}, errTransform
	}
	t := brotlibits.Transforms[id]
	out := Transform{Prefix: t.Prefix, Suffix: t.Suffix}
	switch k := int(t.Kind); {
	case k >= brotlibits.KindOmitLast1:
		out.Kind, out.Omit = OmitLast, k-brotlibits.KindOmitLast1+1
	case k >= brotlibits.KindOmitFirst1:
		out.Kind, out.Omit = OmitFirst, k-brotlibits.KindOmitFirst1+1
	default:
		out.Kind = TransformKind(k)
	}
	return out, nil
}

// AppendTransform appends transformation id of word to dst. The word need not
// be from the dictionary. For an id out of range it returns dst as it was and
// an error.
func AppendTransform(dst []byte, word string, id int) ([]byte, error) {
	if id < 0 || id >= NumTransforms {
		return dst, errTransform
	}
	return brotlibits.AppendTransform(dst, word, id), nil
}

// String returns the name of the value: "identity", "ferment first", "ferment all", "omit first" or "omit last",
// or "unknown" for a value that is none of the constants.
func (k TransformKind) String() string {
	names := [...]string{"identity", "ferment first", "ferment all", "omit first", "omit last"}
	if int(k) < len(names) {
		return names[k]
	}
	return "unknown"
}
