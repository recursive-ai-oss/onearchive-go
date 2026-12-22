package lzx

import (
	"encoding/binary"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// Block types ([MS-PATCH] 2.3.1.1).
const (
	blockVerbatim     = 1
	blockAligned      = 2
	blockUncompressed = 3
)

const (
	numLiterals    = 256
	numLengths     = 249 // symbols of the length tree
	numAligned     = 8
	numPretree     = 20
	maxSlots       = 50
	maxMainSymbols = numLiterals + 8*maxSlots
)

// positionSlots is the number of position slots of each window size, from
// MinWindowBits ([MS-PATCH] 2.1.6).
var positionSlots = [MaxWindowBits - MinWindowBits + 1]int{30, 32, 34, 36, 38, 42, 50}

// footerBits and slotBase describe the formatted offsets of each position slot
// ([MS-PATCH] 2.6.2).
var footerBits, slotBase = func() (bits [maxSlots]uint8, base [maxSlots]uint32) {
	next := uint32(0)
	for s := range base {
		if s >= 4 {
			bits[s] = uint8(min(MaxFooterBits, s/2-1))
		}
		base[s] = next
		next += 1 << bits[s]
	}
	return bits, base
}()

// state is what a stream carries from one frame to the next.
type state struct {
	windowSize int
	mainSize   int // symbols of the main tree

	started   bool   // the stream header has been read
	translate bool   // call translation is on
	fileSize  uint32 // its translation size

	blockType  uint32
	remaining  int  // bytes of the block still to come
	padOdd     bool // the uncompressed block has an odd length
	padPending bool // its padding byte did not arrive with its last bytes

	r0, r1, r2 uint32 // the repeated offsets

	bits bitReader

	mainLengths   [maxMainSymbols]uint8
	lengthLengths [numLengths]uint8

	main, length, aligned, pre tree
}

func (s *state) init(windowBits int) {
	s.windowSize = 1 << windowBits
	s.mainSize = numLiterals + 8*positionSlots[windowBits-MinWindowBits]
	s.reset()
}

// reset returns to the start of a stream.
func (s *state) reset() {
	s.started, s.translate, s.fileSize = false, false, 0
	s.blockType, s.remaining, s.padOdd, s.padPending = 0, 0, false, false
	s.r0, s.r1, s.r2 = 1, 1, 1
	clear(s.mainLengths[:])
	clear(s.lengthLengths[:])
}

// fail returns the error for data that is not what the format requires here.
// Offsets are relative to the frame.
func (s *state) fail(expected string) error {
	e := &FormatError{Format: "lzx", Offset: int64(min(s.bits.used(), len(s.bits.src))), Expected: expected}
	if s.bits.overrun() {
		e.Err = io.ErrUnexpectedEOF
	}
	return e
}

// frame decodes one frame of len(buf)-start bytes from the front of src into
// buf[start:], with the history bytes before start available to matches. It
// returns the number of bytes of src the frame occupies. Call translation is not
// applied.
func (s *state) frame(src, buf []byte, start, history int) (int, error) {
	if start == len(buf) {
		return 0, nil
	}
	b := &s.bits
	*b = bitReader{src: src}
	defer func() { b.src = nil }()
	if s.padPending && len(src) > 0 {
		b.pos, s.padPending = 1, false
	}
	if !s.started {
		if s.translate = b.read(1) == 1; s.translate {
			s.fileSize = b.read(32)
		}
		s.started = true
	}
	for pos := start; pos < len(buf); {
		if s.remaining == 0 {
			if err := s.header(); err != nil {
				return 0, err
			}
			continue
		}
		end := pos + min(s.remaining, len(buf)-pos)
		if s.blockType == blockUncompressed {
			if end-pos > len(src)-b.pos {
				b.pos = len(src) + 2 // the input ran out
				return 0, s.fail("the bytes of an uncompressed block")
			}
			b.pos += copy(buf[pos:end], src[b.pos:])
		} else if err := s.tokens(buf[:end], pos, pos-start+history); err != nil {
			return 0, err
		}
		s.remaining -= end - pos
		pos = end
		if s.remaining == 0 && s.blockType == blockUncompressed && s.padOdd {
			if b.pos < len(src) {
				b.pos++
			} else {
				s.padPending = true
			}
		}
	}
	if s.blockType != blockUncompressed {
		b.align()
	}
	if b.pos > len(src) {
		return 0, s.fail("the rest of the frame")
	}
	return b.pos, nil
}

// header reads a block header and what belongs to it, up to the first token or
// raw byte ([MS-PATCH] 2.3).
func (s *state) header() error {
	b := &s.bits
	s.blockType = b.read(3)
	s.remaining = int(b.read(24))
	switch s.blockType {
	case blockVerbatim, blockAligned:
		if err := s.trees(); err != nil {
			return err
		}
	case blockUncompressed:
		// 1 to 16 bits of padding: on a word boundary a whole word ([MS-PATCH] 2.3.2.1).
		if b.n%16 == 0 {
			b.read(16)
		}
		b.align()
		if b.pos > len(b.src)-12 {
			b.pos = len(b.src) + 2
			return s.fail("the repeated offsets of an uncompressed block")
		}
		r := b.src[b.pos:][:12]
		s.r0 = binary.LittleEndian.Uint32(r)
		s.r1 = binary.LittleEndian.Uint32(r[4:])
		s.r2 = binary.LittleEndian.Uint32(r[8:])
		b.pos += 12
		s.padOdd = s.remaining&1 != 0
		return nil
	default:
		return s.fail("a block type of 1, 2 or 3")
	}
	if b.overrun() {
		return s.fail("a block header")
	}
	return nil
}

// trees reads the trees of a verbatim or aligned offset block ([MS-PATCH] 2.5).
func (s *state) trees() error {
	b := &s.bits
	if s.blockType == blockAligned {
		var lengths [numAligned]uint8
		for i := range lengths {
			lengths[i] = uint8(b.read(3))
		}
		if !s.aligned.build(lengths[:]) {
			return s.fail("an aligned offset tree that is not oversubscribed")
		}
	}
	for _, part := range [...][]uint8{s.mainLengths[:numLiterals], s.mainLengths[numLiterals:s.mainSize], s.lengthLengths[:]} {
		if err := s.pathLengths(part); err != nil {
			return err
		}
	}
	if !s.main.build(s.mainLengths[:s.mainSize]) {
		return s.fail("a main tree that is not oversubscribed")
	}
	if !s.length.build(s.lengthLengths[:]) {
		return s.fail("a length tree that is not oversubscribed")
	}
	return nil
}

// pathLengths reads a pretree and, coded with it, the changes to lengths.
func (s *state) pathLengths(lengths []uint8) error {
	b := &s.bits
	var pre [numPretree]uint8
	for i := range pre {
		pre[i] = uint8(b.read(4))
	}
	if !s.pre.build(pre[:]) {
		return s.fail("a pretree that is not oversubscribed")
	}
	for i := 0; i < len(lengths); {
		code := s.pre.decode(b)
		run := 1
		var value uint8
		switch {
		case code < 0:
			return s.fail("a pretree code")
		case code <= maxCodeBits:
			value = uint8((int(lengths[i]) - code + 17) % 17)
		case code == 17:
			run = 4 + int(b.read(4))
		case code == 18:
			run = 20 + int(b.read(5))
		default:
			run = 4 + int(b.read(1))
			same := s.pre.decode(b)
			if same < 0 || same > maxCodeBits {
				return s.fail("a path length after a run code")
			}
			// One length for the whole run, from the first element's previous one.
			value = uint8((int(lengths[i]) - same + 17) % 17)
		}
		if run > len(lengths)-i {
			return s.fail("a run that ends inside the tree")
		}
		for j := range lengths[i : i+run] {
			lengths[i+j] = value
		}
		i += run
	}
	return nil
}

// tokens decodes literals and matches until out, a prefix of the frame buffer
// that ends with the block or the frame, is full ([MS-PATCH] 2.7). history is the
// number of bytes before pos that have been decoded.
func (s *state) tokens(out []byte, pos, history int) error {
	b := &s.bits
	first := pos - history // where the decoded bytes begin
	aligned := s.blockType == blockAligned
	for pos < len(out) {
		symbol := s.main.decode(b)
		if symbol < numLiterals {
			if symbol < 0 {
				return s.fail("a main tree code")
			}
			out[pos] = byte(symbol)
			pos++
			continue
		}
		symbol -= numLiterals
		length := symbol&7 + 2
		if length == 9 {
			footer := s.length.decode(b)
			if footer < 0 {
				return s.fail("a length tree code")
			}
			length += footer
		}
		var offset uint32
		switch slot := symbol >> 3; slot {
		case 0:
			offset = s.r0
		case 1:
			offset = s.r1
			s.r0, s.r1 = s.r1, s.r0
		case 2:
			offset = s.r2
			s.r0, s.r2 = s.r2, s.r0
		default:
			// main has no symbols beyond the slots of the window.
			slot := min(slot, maxSlots-1)
			n := uint(footerBits[slot])
			formatted := slotBase[slot]
			if aligned && n >= 3 {
				formatted += b.read(n-3) << 3
				low := s.aligned.decode(b)
				if low < 0 {
					return s.fail("an aligned offset tree code")
				}
				formatted += uint32(low)
			} else {
				formatted += b.read(n)
			}
			offset = formatted - 2
			s.r0, s.r1, s.r2 = offset, s.r0, s.r1
		}
		if length > len(out)-pos {
			return s.fail("a match that ends inside its block and frame")
		}
		if offset == 0 || int64(offset) > int64(min(pos-first, s.windowSize)) {
			return s.fail("a match offset inside the decoded window")
		}
		from := pos - int(offset)
		if int(offset) >= length {
			copy(out[pos:pos+length], out[from:])
			pos += length
		} else {
			// The match overlaps itself: each copy doubles what can be copied.
			for end := pos + length; pos < end; {
				pos += copy(out[pos:end], out[from:pos])
			}
		}
	}
	if b.overrun() {
		return s.fail("the tokens of the block")
	}
	return nil
}

// limiter returns the meter for one stream, after checking what the limits say
// about its window.
func limiter(l Limits, windowBits int) (core.Meter, error) {
	ratio := l
	if ratio.MaxExpansionRatio == 0 {
		ratio.MaxExpansionRatio = Unlimited
	}
	window := uint64(1) << windowBits
	err := core.CheckWindow(l, "lzx", window, Unlimited)
	if err == nil {
		err = core.CheckMemory(l, "lzx", window, Unlimited)
	}
	return core.NewMeter(ratio, "lzx", ""), err
}
