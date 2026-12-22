package lz4

import (
	"encoding/binary"
	"io"
	"math"

	"recursiveai.org/go/onearchive/internal/xxhash"
)

const (
	frameMagic     = 0x184D2204
	legacyMagic    = 0x184C2102
	skippableMagic = 0x184D2A50 // the low four bits are free

	flagVersion         = 0x40
	flagIndependent     = 0x20
	flagBlockChecksum   = 0x10
	flagContentSize     = 0x08
	flagContentChecksum = 0x04
	flagReserved        = 0x02
	flagDictionary      = 0x01

	storedBlock = 1 << 31

	maxHeader = 19

	legacyBlockSize = 8 << 20
	legacyBound     = legacyBlockSize + legacyBlockSize/255 + 16
)

var errTruncated = io.ErrUnexpectedEOF

func truncated(offset int64, expected string) error {
	return &FormatError{Format: "lz4", Offset: offset, Expected: expected, Err: errTruncated}
}

func isMagic(v uint32) bool {
	return v == frameMagic || v == legacyMagic || v&^15 == skippableMagic
}

// Header is the descriptor of a frame.
type Header struct {
	BlockMaxSize    int    // 64 KiB, 256 KiB, 1 MiB or 4 MiB
	Independent     bool   // blocks do not refer to one another
	BlockChecksum   bool   // every block is followed by a checksum
	ContentChecksum bool   // the frame ends with a checksum of its content
	ContentSize     int64  // decoded length of the frame; -1 if not declared
	DictionaryID    uint32 // meaningful only if HasDictionaryID
	HasDictionaryID bool
	Length          int // bytes of the header, magic number included
}

// headerLength returns the length of a header with the given FLG byte.
func headerLength(flags byte) int {
	n := 7
	if flags&flagContentSize != 0 {
		n += 8
	}
	if flags&flagDictionary != 0 {
		n += 4
	}
	return n
}

// ParseHeader parses the frame header at the start of b. A b that ends inside
// the header is an error that matches io.ErrUnexpectedEOF. Skippable and
// legacy frames have no such header and are format errors.
func ParseHeader(b []byte) (Header, error) {
	var h Header
	if len(b) < 4 {
		return h, truncated(int64(len(b)), "a frame magic number")
	}
	if binary.LittleEndian.Uint32(b) != frameMagic {
		return h, formatError(0, "the LZ4 frame magic number")
	}
	if len(b) < 5 {
		return h, truncated(int64(len(b)), "a frame descriptor")
	}
	flags := b[4]
	if flags&0xC0 != flagVersion {
		return h, formatError(4, "frame format version 01")
	}
	if flags&flagReserved != 0 {
		return h, formatError(4, "a zero reserved bit")
	}
	n := headerLength(flags)
	if len(b) < n {
		return h, truncated(int64(len(b)), "a frame descriptor")
	}
	bd := b[5]
	if bd&0x8F != 0 {
		return h, formatError(5, "zero reserved bits")
	}
	code := int(bd >> 4)
	if code < 4 {
		return h, formatError(5, "a block maximum size code from 4 to 7")
	}
	if byte(xxhash.Sum32(b[4:n-1], 0)>>8) != b[n-1] {
		return h, checksumError(int64(n-1), "header")
	}
	h = Header{
		BlockMaxSize:    1 << (8 + 2*code),
		Independent:     flags&flagIndependent != 0,
		BlockChecksum:   flags&flagBlockChecksum != 0,
		ContentChecksum: flags&flagContentChecksum != 0,
		ContentSize:     -1,
		Length:          n,
	}
	at := 6
	if flags&flagContentSize != 0 {
		v := binary.LittleEndian.Uint64(b[at:])
		if v > math.MaxInt64 {
			return Header{}, formatError(int64(at), "a content size below 2^63")
		}
		h.ContentSize = int64(v)
		at += 8
	}
	if flags&flagDictionary != 0 {
		h.DictionaryID = binary.LittleEndian.Uint32(b[at:])
		h.HasDictionaryID = true
	}
	return h, nil
}

// dictionary returns the content of the dictionary for a frame.
func (c *readerConfig) dictionary(h *Header) ([]byte, error) {
	d := c.dict
	if id := h.DictionaryID; id != 0 {
		if d != nil && d.id != 0 && d.id != id {
			d = nil
		}
		for _, candidate := range c.dicts {
			if candidate != nil && candidate.id == id {
				d = candidate
				break
			}
		}
		if d == nil {
			return nil, &DictionaryError{Format: "lz4", ID: id}
		}
	}
	if d == nil {
		return nil, nil
	}
	return d.data, nil
}

// DecodedSize walks the frames of src without decoding them and returns the sum
// of the content sizes they declare. known is false if a frame declares none,
// as legacy frames cannot; skippable frames count as empty. The blocks are not
// validated, and the declared sizes are the input's claim, not a fact.
func DecodedSize(src []byte) (size int64, known bool, err error) {
	known = true
	pos := 0
	// need returns the next n bytes.
	need := func(n uint64) ([]byte, error) {
		if n > uint64(len(src)-pos) {
			return nil, truncated(int64(len(src)), "the rest of a frame")
		}
		b := src[pos : pos+int(n)]
		pos += int(n)
		return b, nil
	}
	word := func() (uint32, error) {
		b, err := need(4)
		if err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint32(b), nil
	}
	for first := true; first || pos < len(src); first = false {
		start := pos
		magic, err := word()
		if err != nil {
			return 0, false, err
		}
		switch {
		case magic&^15 == skippableMagic:
			n, err := word()
			if err != nil {
				return 0, false, err
			}
			if _, err := need(uint64(n)); err != nil {
				return 0, false, err
			}
		case magic == legacyMagic:
			known = false
			for pos < len(src) {
				n, err := word()
				if err != nil {
					return 0, false, err
				}
				if isMagic(n) {
					pos -= 4
					break
				}
				if n == 0 {
					break
				}
				if _, err := need(uint64(n)); err != nil {
					return 0, false, err
				}
			}
		default:
			h, err := ParseHeader(src[start:])
			if err != nil {
				return 0, false, err
			}
			pos = start + h.Length
			if h.ContentSize < 0 {
				known = false
			} else if size += min(h.ContentSize, math.MaxInt64-size); size < 0 {
				size = math.MaxInt64
			}
			for {
				w, err := word()
				if err != nil {
					return 0, false, err
				}
				if w == 0 {
					break
				}
				n := uint64(w &^ storedBlock)
				if h.BlockChecksum {
					n += 4
				}
				if _, err := need(n); err != nil {
					return 0, false, err
				}
			}
			if h.ContentChecksum {
				if _, err := need(4); err != nil {
					return 0, false, err
				}
			}
		}
	}
	if !known {
		size = 0
	}
	return size, known, nil
}
