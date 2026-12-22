package lz4

import "errors"

// A block is a series of sequences, each some literals and then a match, and
// last literals that end it (Block Format, "Compressed block format"). These
// write one, for a program that chooses its own matches.
//
// The format also requires of a block that its last 5 bytes are literals and
// that its last match starts at least 12 bytes before its end ("End of block
// restrictions"). The writers of single sequences cannot see the whole block:
// that is the caller's to keep, or decoders may refuse the block.

// AppendSequence appends to dst one sequence: the literals, then a match of
// length bytes starting offset bytes back, offset from 1 to 65535 and length at
// least 4. dst must not overlap literals.
func AppendSequence(dst, literals []byte, offset, length int) ([]byte, error) {
	if offset < 1 || offset > maxOffset || length < minMatch {
		return dst, errors.New("lz4: a match needs an offset from 1 to 65535 and a length of 4 or more")
	}
	return appendSequence(dst, literals, offset, length), nil
}

// AppendLastLiterals appends the end of a block, which every block has, even
// without literals. dst must not overlap literals.
func AppendLastLiterals(dst, literals []byte) []byte {
	return appendLastLiterals(dst, literals)
}

// SequenceSize returns the bytes AppendSequence appends for a number of
// literals and a match length. Neither may be negative, and length must be at
// least 4. There is no error for arguments that are not: a length under 4 counts
// as 4, and a negative literals is added as it is, so that the result is
// 3 + literals plus the length bytes of the match (SequenceSize(-10, 4) is -7).
func SequenceSize(literals, length int) int {
	// The token and the offset, the literals, and the length bytes of each.
	return 3 + literals + extraLengthBytes(literals) + extraLengthBytes(length-minMatch)
}

// extraLengthBytes is the number of bytes that follow a token for a length
// whose nibble value is n.
func extraLengthBytes(n int) int {
	if n < 15 {
		return 0
	}
	return (n-15)/255 + 1
}
