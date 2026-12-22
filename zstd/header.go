package zstd

import (
	"encoding/binary"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

const (
	frameMagic     = 0xFD2FB528
	skippableMagic = 0x184D2A50 // the low four bits are free

	maxBlockSize = zstdcore.MaxBlockSize
	slack        = zstdcore.Slack
	maxDistance  = zstdcore.MaxDistance

	blockRaw        = int(zstdcore.RawBlock)
	blockRLE        = int(zstdcore.RLEBlock)
	blockCompressed = int(zstdcore.CompressedBlock)

	// maxHeader is the longest frame header, magic number included.
	maxHeader = 18
)

// Header describes the frame that starts a piece of input: a Zstandard frame,
// or a skippable frame.
type Header struct {
	// Skippable is true for a skippable frame, of which only Variant,
	// UserDataSize and Length are set.
	Skippable    bool
	Variant      int    // the low four bits of a skippable frame's magic number
	UserDataSize uint32 // bytes of user data following a skippable frame's header

	SingleSegment bool // the frame has no window descriptor; its window is its content
	Checksum      bool // the frame ends with a checksum of its content
	// ContentSize is the decoded length of the frame, or -1 if the frame does
	// not declare it. A declared length of 2^63 or more reads as math.MaxInt64.
	ContentSize  int64
	WindowSize   uint64 // how far back the frame may refer
	DictionaryID uint32 // the dictionary the frame names; 0 if none

	Length int // bytes of the header, magic number included
}

// headerLength returns the length of a frame header, magic number included,
// with the given descriptor byte.
func headerLength(fhd byte) int {
	n := 5
	single := fhd&0x20 != 0
	if !single {
		n++
	}
	n += int([4]byte{0, 1, 2, 4}[fhd&3])
	switch fhd >> 6 {
	case 0:
		if single {
			n++
		}
	case 1:
		n += 2
	case 2:
		n += 4
	case 3:
		n += 8
	}
	return n
}

// ParseHeader parses the header of the frame at the start of b. A b that ends
// inside the header is an error that matches io.ErrUnexpectedEOF; more bytes
// may make it valid. It does not limit what the header declares.
func ParseHeader(b []byte) (Header, error) {
	var h Header
	if len(b) < 4 {
		return h, truncated(int64(len(b)), "a frame magic number")
	}
	magic := binary.LittleEndian.Uint32(b)
	if magic&^15 == skippableMagic {
		if len(b) < 8 {
			return h, truncated(int64(len(b)), "the size of a skippable frame")
		}
		return Header{Skippable: true, Variant: int(magic & 15), UserDataSize: binary.LittleEndian.Uint32(b[4:]), Length: 8}, nil
	}
	if magic != frameMagic {
		return h, formatError(0, "a Zstandard or skippable frame magic number")
	}
	if len(b) < 5 {
		return h, truncated(int64(len(b)), "a frame header descriptor")
	}
	fhd := b[4]
	if fhd&0x08 != 0 {
		return h, formatError(4, "a zero reserved bit")
	}
	n := headerLength(fhd)
	if len(b) < n {
		return h, truncated(int64(len(b)), "a frame header")
	}
	h = Header{SingleSegment: fhd&0x20 != 0, Checksum: fhd&0x04 != 0, ContentSize: -1, Length: n}
	at := 5
	if !h.SingleSegment {
		base := uint64(1) << (10 + b[at]>>3)
		h.WindowSize = base + base/8*uint64(b[at]&7)
		at++
	}
	switch fhd & 3 {
	case 1:
		h.DictionaryID = uint32(b[at])
		at++
	case 2:
		h.DictionaryID = uint32(binary.LittleEndian.Uint16(b[at:]))
		at += 2
	case 3:
		h.DictionaryID = binary.LittleEndian.Uint32(b[at:])
		at += 4
	}
	var size uint64
	declared := true
	switch fhd >> 6 {
	case 0:
		if h.SingleSegment {
			size = uint64(b[at])
		} else {
			declared = false
		}
	case 1:
		size = uint64(binary.LittleEndian.Uint16(b[at:])) + 256
	case 2:
		size = uint64(binary.LittleEndian.Uint32(b[at:]))
	case 3:
		size = binary.LittleEndian.Uint64(b[at:])
	}
	if declared {
		h.ContentSize = core.Clamp(size)
		if h.SingleSegment {
			h.WindowSize = size
		}
	}
	return h, nil
}
