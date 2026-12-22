package zstdcore

import (
	"encoding/binary"
	"errors"
	"math"
)

const (
	frameMagic = 0xFD2FB528

	// MaxBlockSize is the format's bound on a block, decoded or not (RFC 8878
	// 3.1.1.2.4).
	MaxBlockSize = 128 << 10
)

// FrameHeader is what a frame says before its first block (RFC 8878 3.1.1.1).
type FrameHeader struct {
	// WindowLog, from 10 to 41, gives the window of 1<<WindowLog bytes. It is
	// not used with SingleSegment.
	WindowLog int
	// SingleSegment leaves the window out: it is the content, whose size must
	// be declared.
	SingleSegment bool
	// HasContentSize declares ContentSize, the length of the frame's content.
	HasContentSize bool
	ContentSize    int64
	DictionaryID   uint32 // 0: none
	// Checksum says that the last block is followed by the low four bytes,
	// little endian, of the XXH64 of the content with seed 0.
	Checksum bool
}

var errHeader = errors.New("zstdcore: a frame header needs a window log of 10 to 41, or a single segment with a content size, and no negative size")

// AppendFrameHeader appends the magic number and header of a frame to dst.
// After it come the blocks, the last of them marked so, and the checksum if h
// asks for one. zstd.AppendSkippableFrame writes the other kind of frame.
func AppendFrameHeader(dst []byte, h FrameHeader) ([]byte, error) {
	if h.HasContentSize && h.ContentSize < 0 || h.SingleSegment && !h.HasContentSize ||
		!h.SingleSegment && (h.WindowLog < MinWindowLog || h.WindowLog > 41) {
		return dst, errHeader
	}
	dst = binary.LittleEndian.AppendUint32(dst, frameMagic)
	at := len(dst)
	var fhd byte
	if h.Checksum {
		fhd |= 0x04
	}
	dst = append(dst, 0)
	if h.SingleSegment {
		fhd |= 0x20
	} else {
		dst = append(dst, byte(h.WindowLog-10)<<3)
	}
	switch id := h.DictionaryID; {
	case id == 0:
	case id < 1<<8:
		fhd |= 1
		dst = append(dst, byte(id))
	case id < 1<<16:
		fhd |= 2
		dst = binary.LittleEndian.AppendUint16(dst, uint16(id))
	default:
		fhd |= 3
		dst = binary.LittleEndian.AppendUint32(dst, id)
	}
	if size := h.ContentSize; h.HasContentSize {
		switch {
		case size < 256 && h.SingleSegment:
			dst = append(dst, byte(size))
		case size >= 256 && size < 256+1<<16:
			fhd |= 1 << 6
			dst = binary.LittleEndian.AppendUint16(dst, uint16(size-256))
		case uint64(size) <= math.MaxUint32:
			fhd |= 2 << 6
			dst = binary.LittleEndian.AppendUint32(dst, uint32(size))
		default:
			fhd |= 3 << 6
			dst = binary.LittleEndian.AppendUint64(dst, uint64(size))
		}
	}
	dst[at] = fhd
	return dst, nil
}
