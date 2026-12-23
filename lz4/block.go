package lz4

import "encoding/binary"

// blockStatus says why a block was refused.
type blockStatus uint8

const (
	blockOK        blockStatus = iota
	blockTruncated             // the input ends inside a sequence
	blockOffset                // a match offset of 0 or reaching before the history
	blockOverflow              // the output does not fit
	blockEnd                   // the end-of-block conditions are not met
)

func (s blockStatus) expected() string {
	switch s {
	case blockOffset:
		return "a match offset inside the history"
	case blockOverflow:
		return "a block that decodes to no more than its bound"
	case blockEnd:
		return "a block ending in literals as the block format requires"
	}
	return "the rest of a sequence"
}

// The end-of-block conditions of the Block Format: the last five bytes are
// literals and the last match starts at least twelve bytes before the end.
const (
	lastLiterals = 5
	matchMargin  = 12
)

// wildInput is the input that must be left of a block for decodeBlock to write
// more than a sequence holds. A valid rest of a block of n bytes decodes to more
// than n-n/255-3 bytes (a sequence yields at least what it takes, less the
// length bytes of its literals), so with this much left such writes end inside
// the block's own output.
const wildInput = 64

// decodeBlock decodes src into dst from index di. dst[:di] is history that
// matches may copy from, dict is further history in front of dst[0], and
// len(dst) bounds the output. It returns the index after the output, or the
// status and the offset in src where it failed. A block that decodes writes
// nothing beyond its output; one that fails may have used any of dst[di:].
func decodeBlock(dst []byte, di int, src, dict []byte) (int, int, blockStatus) {
	si, lastMatch := 0, -1
	for {
		if si >= len(src) {
			return di, si, blockTruncated
		}
		token := int(src[si])
		si++
		n := token >> 4
		length := token & 15
		var offset int
		if n < 15 && si+wildInput <= len(src) && di+34 <= len(dst) {
			// Room for the longest short sequence, 14 literals and a match
			// of 18, lets both be copied in fixed pieces. The input left is
			// more than these literals and the offset, so the block does
			// not end here, and it decodes to enough that the pieces stay
			// within the block's output.
			in, out := (*[18]byte)(src[si:]), (*[34]byte)(dst[di:])
			*(*[16]byte)(out[:]) = *(*[16]byte)(in[:])
			k := n & 15
			offset = int(in[k]) | int(in[k+1])<<8
			si += n + 2
			di += n
			// From 8 bytes back on, each piece reads only what is written.
			if length != 15 && offset >= 8 && offset <= di {
				from := (*[18]byte)(dst[di-offset:])
				var to *[18]byte
				if k < 15 {
					to = (*[18]byte)(out[k:])
				} else {
					to = (*[18]byte)(dst[di:])
				}
				*(*[8]byte)(to[0:]) = *(*[8]byte)(from[0:])
				*(*[8]byte)(to[8:]) = *(*[8]byte)(from[8:])
				*(*[2]byte)(to[16:]) = *(*[2]byte)(from[16:])
				lastMatch = di
				di += length + minMatch
				continue
			}
		} else {
			if n == 15 {
				for {
					if si >= len(src) {
						return di, si, blockTruncated
					}
					b := src[si]
					si++
					n += int(b)
					// More literals than input is truncation; stopping
					// here also keeps the sum from overflowing.
					if n > len(src) {
						return di, len(src), blockTruncated
					}
					if b != 255 {
						break
					}
				}
			}
			if n > len(src)-si {
				return di, len(src), blockTruncated
			}
			if n > len(dst)-di {
				return di, si, blockOverflow
			}
			copy(dst[di:], src[si:si+n])
			si += n
			di += n
			if si == len(src) {
				if lastMatch >= 0 && (n < lastLiterals || di-lastMatch < matchMargin) {
					return di, si, blockEnd
				}
				return di, si, blockOK
			}
			if si+2 > len(src) {
				return di, len(src), blockTruncated
			}
			offset = int(binary.LittleEndian.Uint16(src[si:]))
			si += 2
		}
		if length == 15 {
			for {
				if si >= len(src) {
					return di, si, blockTruncated
				}
				b := src[si]
				si++
				length += int(b)
				if length > len(dst)-di {
					return di, si, blockOverflow
				}
				if b != 255 {
					break
				}
			}
		}
		length += minMatch
		if offset == 0 {
			return di, si, blockOffset
		}
		if length > len(dst)-di {
			return di, si, blockOverflow
		}
		lastMatch = di
		m := di - offset
		if m < 0 {
			if -m > len(dict) {
				return di, si, blockOffset
			}
			c := copy(dst[di:di+length], dict[len(dict)+m:])
			di += c
			length -= c
			m = 0
			if length == 0 {
				continue
			}
		}
		end := di + length
		switch {
		case end+16 > len(dst) || len(src)-si < wildInput:
			// Near the end nothing is written beyond the match. The source grows as it is copied, so an overlapping match
			// repeats its last offset bytes.
			for di < end {
				di += copy(dst[di:end], dst[m:di])
			}
		case offset >= 16:
			for {
				*(*[16]byte)(dst[di:]) = *(*[16]byte)(dst[m:])
				di += 16
				m += 16
				if di >= end {
					break
				}
			}
		case offset >= 8:
			for {
				*(*[8]byte)(dst[di:]) = *(*[8]byte)(dst[m:])
				di += 8
				m += 8
				if di >= end {
					break
				}
			}
		default:
			// Eight bytes one at a time make the start of the repetition.
			// From there on the bytes a whole number of periods back, at
			// least 8, are the same.
			from := (*[8]byte)(dst[m:])
			to := (*[8]byte)(dst[di:])
			for i := range to {
				to[i] = from[i]
			}
			back := (7 + offset) / offset * offset
			for p := di + 8; p < end; p += 8 {
				*(*[8]byte)(dst[p:]) = *(*[8]byte)(dst[p-back:])
			}
		}
		di = end
	}
}

// measureBlock validates src as decodeBlock does and returns the decoded size
// without producing it, stopping with blockOverflow above limit.
func measureBlock(src []byte, history, limit int) (int, int, blockStatus) {
	si, di, lastMatch := 0, 0, -1
	for {
		if si >= len(src) {
			return di, si, blockTruncated
		}
		token := int(src[si])
		si++
		n := token >> 4
		if n == 15 {
			for {
				if si >= len(src) {
					return di, si, blockTruncated
				}
				b := src[si]
				si++
				n += int(b)
				if n > len(src) {
					return di, len(src), blockTruncated
				}
				if b != 255 {
					break
				}
			}
		}
		if n > len(src)-si {
			return di, len(src), blockTruncated
		}
		if n > limit-di {
			return di, si, blockOverflow
		}
		si += n
		di += n
		if si == len(src) {
			if lastMatch >= 0 && (n < lastLiterals || di-lastMatch < matchMargin) {
				return di, si, blockEnd
			}
			return di, si, blockOK
		}
		if si+2 > len(src) {
			return di, len(src), blockTruncated
		}
		offset := int(binary.LittleEndian.Uint16(src[si:]))
		si += 2
		length := token & 15
		if length == 15 {
			for {
				if si >= len(src) {
					return di, si, blockTruncated
				}
				b := src[si]
				si++
				length += int(b)
				if length > limit-di {
					return di, si, blockOverflow
				}
				if b != 255 {
					break
				}
			}
		}
		length += minMatch
		if offset == 0 || offset-di > history {
			return di, si, blockOffset
		}
		if length > limit-di {
			return di, si, blockOverflow
		}
		lastMatch = di
		di += length
	}
}
