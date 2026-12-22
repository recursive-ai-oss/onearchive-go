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

// decodeBlock decodes src into dst from index di. dst[:di] is history that
// matches may copy from, dict is further history in front of dst[0], and
// len(dst) bounds the output. It returns the index after the output, or the
// status and the offset in src where it failed. Bytes of dst beyond the output
// may be used as scratch.
func decodeBlock(dst []byte, di int, src, dict []byte) (int, int, blockStatus) {
	si, lastMatch := 0, -1
	for {
		if si >= len(src) {
			return di, si, blockTruncated
		}
		token := int(src[si])
		si++
		n := token >> 4
		if n < 15 && si+16 <= len(src) && di+16 <= len(dst) {
			*(*[16]byte)(dst[di:]) = *(*[16]byte)(src[si:])
			if n > len(src)-si {
				return di, len(src), blockTruncated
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
		case offset >= 16 && end+16 <= len(dst):
			for {
				*(*[16]byte)(dst[di:]) = *(*[16]byte)(dst[m:])
				di += 16
				m += 16
				if di >= end {
					break
				}
			}
		case offset >= 8 && end+8 <= len(dst):
			for {
				*(*[8]byte)(dst[di:]) = *(*[8]byte)(dst[m:])
				di += 8
				m += 8
				if di >= end {
					break
				}
			}
		default:
			// The source grows as it is copied, so an overlapping match
			// repeats its last offset bytes.
			for di < end {
				di += copy(dst[di:end], dst[m:di])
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
