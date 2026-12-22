package zstdcore

import (
	"encoding/binary"
	"errors"
	"math"
)

// Slack is the room BlockDecoder.Decode needs past the last byte it may write,
// so that copies can move whole words.
const Slack = 32

// BlockDecoder decodes the compressed blocks of one frame after another: it
// holds what a block may take over from those before it. The zero value must be
// Reset before use.
type BlockDecoder struct {
	rep        Repeats
	huf        *HuffmanTable // nil until a block or the dictionary gives one
	ll, of, ml *seqTable     // likewise
	window     uint
	blockMax   int
	ready      bool
	dict       []byte // reachable while the history starts at the frame's start

	hufStore                  HuffmanTable
	llStore, ofStore, mlStore seqTable
	hufScratch                hufScratch
	norm                      [maxMLCode + 1]int16
	lits                      []byte // decoded literals
}

// Reset prepares d for a frame with a window of windowSize bytes. e, which may
// be nil, and dictionary are a dictionary's tables and content; d refers to
// both until the next Reset.
func (d *BlockDecoder) Reset(windowSize uint64, e *Entropy, dictionary []byte) {
	d.window, d.blockMax = uint(min(windowSize, math.MaxInt/4)), int(min(windowSize, MaxBlockSize))
	d.ready = true
	d.rep = InitialRepeats()
	d.huf, d.ll, d.of, d.ml, d.dict = nil, nil, nil, nil, dictionary
	if e != nil && e.parsed {
		d.rep = e.rep
		d.huf, d.ll, d.of, d.ml = &e.huf, &e.ll, &e.of, &e.ml
	}
}

// BlockSize is the most a block of the frame may hold: the window, at most
// MaxBlockSize.
func (d *BlockDecoder) BlockSize() int { return d.blockMax }

// DropDictionary tells d that out no longer holds the start of the frame's
// content, having been moved to make room: matches can then no longer reach the
// dictionary's content.
func (d *BlockDecoder) DropDictionary() { d.dict = nil }

// Decode decodes the content of a compressed block, what follows its header,
// into out[op:], and returns where the decoded bytes end. It writes nothing at
// or past end, save up to Slack bytes it may overwrite; out must be at least
// end+Slack long. The frame's history so far is out[base:op], and matches may
// reach it, within the window. After an error d must be Reset.
func (d *BlockDecoder) Decode(content, out []byte, base, op, end int) (int, error) {
	if !d.ready || base < 0 || base > op || op > end || end > len(out)-Slack {
		return op, errors.New("zstdcore: a decoder that is not Reset, or positions out does not hold")
	}
	return d.decode(content, out, base, op, end)
}

// literals reads the literals section at the start of src (RFC 8878
// 3.1.1.3.1). It returns the literals as a slice that may run past their end,
// their number and the bytes of src used.
func (d *BlockDecoder) literals(src []byte) (lits []byte, n, used int, err error) {
	if len(src) == 0 {
		return nil, 0, 0, corrupt(0, "a literals section")
	}
	b0 := int(src[0])
	kind, format := b0&3, b0>>2&3
	if kind < 2 { // raw or RLE
		var size, head int
		switch format {
		case 0, 2:
			size, head = b0>>3, 1
		case 1:
			head = 2
			if len(src) >= head {
				size = b0>>4 + int(src[1])<<4
			}
		case 3:
			head = 3
			if len(src) >= head {
				size = b0>>4 + int(src[1])<<4 + int(src[2])<<12
			}
		}
		if head > len(src) {
			return nil, 0, 0, corrupt(len(src), "a literals section header")
		}
		if size > d.blockMax {
			return nil, 0, 0, corrupt(0, "literals no longer than a block")
		}
		if kind == 0 {
			if size > len(src)-head {
				return nil, 0, 0, corrupt(len(src), "the rest of the literals")
			}
			return src[head:], size, head + size, nil
		}
		if head >= len(src) {
			return nil, 0, 0, corrupt(len(src), "the byte of RLE literals")
		}
		d.litBuffer(size)
		fill(d.lits[:size], src[head])
		return d.lits, size, head + 1, nil
	}

	head := 3
	if format >= 2 {
		head = format + 2
	}
	if head > len(src) {
		return nil, 0, 0, corrupt(len(src), "a literals section header")
	}
	var v uint64
	for i := head - 1; i >= 0; i-- {
		v = v<<8 | uint64(src[i])
	}
	width := [4]uint{10, 10, 14, 18}[format]
	size := int(v >> 4 & (1<<width - 1))
	packed := int(v >> (4 + width) & (1<<width - 1))
	if size > d.blockMax {
		return nil, 0, 0, corrupt(0, "literals no longer than a block")
	}
	if packed > len(src)-head {
		return nil, 0, 0, corrupt(len(src), "the rest of the literals")
	}
	body := src[head : head+packed]
	if kind == 2 {
		n, err := d.hufStore.readTree(body, &d.hufScratch)
		if err != nil {
			d.huf = nil
			return nil, 0, 0, shift(err, head)
		}
		d.huf, body = &d.hufStore, body[n:]
	} else if d.huf == nil {
		return nil, 0, 0, corrupt(0, "a Huffman tree before treeless literals")
	}
	d.litBuffer(size)
	out := d.lits[:size]
	var ok bool
	if format == 0 {
		ok = d.huf.decode(body, out)
	} else {
		ok = d.huf.decode4(body, out)
	}
	if !ok {
		return nil, 0, 0, corrupt(head, "Huffman streams that end with their last literal")
	}
	return d.lits, size, head + packed, nil
}

func (d *BlockDecoder) litBuffer(size int) {
	if cap(d.lits) < size+Slack {
		d.lits = make([]byte, max(size+Slack, min(2*cap(d.lits), MaxBlockSize+Slack)))
	}
	d.lits = d.lits[:cap(d.lits)]
}

func fill(b []byte, c byte) {
	if len(b) == 0 {
		return
	}
	b[0] = c
	for n := 1; n < len(b); n *= 2 {
		copy(b[n:], b[:n])
	}
}

// table reads the description of one alphabet's table as its compression mode
// says (RFC 8878 3.1.1.3.2.1) and returns it with the bytes used.
func (d *BlockDecoder) table(src []byte, mode byte, k *seqKind, previous, store *seqTable) (*seqTable, int, error) {
	switch mode {
	case 0:
		return k.predefined, 0, nil
	case 1:
		if len(src) == 0 || int(src[0]) > k.maxSymbol {
			return nil, 0, corrupt(0, "the symbol of an RLE "+k.name+" table")
		}
		store.single(k, int(src[0]))
		return store, 1, nil
	case 2:
		norm := d.norm[:k.maxSymbol+1]
		log, _, used, err := readNorm(src, norm, k.maxLog)
		if err != nil {
			return nil, 0, err
		}
		store.build(k, norm, log)
		return store, used, nil
	}
	if previous == nil {
		return nil, 0, corrupt(0, "an earlier "+k.name+" table to repeat")
	}
	return previous, 0, nil
}

// decode decodes the content of a compressed block into out[op:], writing
// nothing at or past end, and returns the new op. Matches may reach back to
// out[base:]. out must be at least end+Slack long.
func (d *BlockDecoder) decode(src, out []byte, base, op, end int) (int, error) {
	lits, litLen, pos, err := d.literals(src)
	if err != nil {
		return op, err
	}
	if pos >= len(src) {
		return op, corrupt(pos, "a sequences section")
	}
	count := int(src[pos])
	switch {
	case count < 128:
		pos++
	case count < 255:
		if pos+2 > len(src) {
			return op, corrupt(len(src), "the number of sequences")
		}
		count = (count-128)<<8 + int(src[pos+1])
		pos += 2
	default:
		if pos+3 > len(src) {
			return op, corrupt(len(src), "the number of sequences")
		}
		count = int(binary.LittleEndian.Uint16(src[pos+1:])) + 0x7F00
		pos += 3
	}
	if count == 0 {
		if pos != len(src) {
			return op, corrupt(pos, "the end of a block without sequences")
		}
		if litLen > end-op {
			return op, corrupt(pos, "no more content than a block may hold")
		}
		return op + copy(out[op:], lits[:litLen]), nil
	}
	if pos >= len(src) {
		return op, corrupt(pos, "the compression modes of the sequences")
	}
	modes := src[pos]
	if modes&3 != 0 {
		return op, corrupt(pos, "zero reserved bits")
	}
	pos++
	ll, n, err := d.table(src[pos:], modes>>6, &llKind, d.ll, &d.llStore)
	if err != nil {
		d.ll = nil
		return op, shift(err, pos)
	}
	pos += n
	of, n, err := d.table(src[pos:], modes>>4&3, &ofKind, d.of, &d.ofStore)
	if err != nil {
		d.of = nil
		return op, shift(err, pos)
	}
	pos += n
	ml, n, err := d.table(src[pos:], modes>>2&3, &mlKind, d.ml, &d.mlStore)
	if err != nil {
		d.ml = nil
		return op, shift(err, pos)
	}
	pos += n
	d.ll, d.of, d.ml = ll, of, ml

	stream := src[pos:]
	var br backReader
	if !br.init(stream) {
		return op, corrupt(len(src), "a bitstream of sequences")
	}
	llState := br.read(ll.log)
	ofState := br.read(of.log)
	mlState := br.read(ml.log)
	bitsLeft := br.n

	rep0, rep1, rep2 := d.rep[0], d.rep[1], d.rep[2]
	lp := 0
	out = out[:end+Slack]
	for i := count; i > 0; i-- {
		le := ll.t[llState&(1<<maxLLLog-1)]
		oe := of.t[ofState&(1<<maxLLLog-1)]
		me := ml.t[mlState&(1<<maxLLLog-1)]
		llx, ofx, mlx := uint(le)&0xFF, uint(oe)&0xFF, uint(me)&0xFF
		llNb, ofNb, mlNb := uint(le>>8)&0xFF, uint(oe>>8)&0xFF, uint(me>>8)&0xFF

		v := load(stream, bitsLeft)
		value := uint32(oe>>32) + uint32(v>>(64-ofx))
		v <<= ofx & 63
		matchLen := int(me>>32) + int(v>>(64-mlx))
		v <<= mlx & 63
		extra := ofx + mlx + llx
		if extra+llNb+ofNb+mlNb > 57 {
			v = load(stream, bitsLeft-int(ofx+mlx))
		}
		litCount := int(le>>32) + int(v>>(64-llx))
		bitsLeft -= int(extra)
		if i > 1 {
			if extra+llNb+ofNb+mlNb > 57 {
				v = load(stream, bitsLeft)
			} else {
				v <<= llx & 63
			}
			llState = uint32(le>>16)&0xFFFF + uint32(v>>(64-llNb))
			v <<= llNb & 63
			mlState = uint32(me>>16)&0xFFFF + uint32(v>>(64-mlNb))
			v <<= mlNb & 63
			ofState = uint32(oe>>16)&0xFFFF + uint32(v>>(64-ofNb))
			bitsLeft -= int(llNb + mlNb + ofNb)
		}

		// Repeat offsets (RFC 8878 3.1.1.5).
		var offset uint32
		if ofx > 1 {
			offset = value - 3
			rep2, rep1, rep0 = rep1, rep0, offset
		} else {
			if litCount == 0 {
				value++
			}
			switch value {
			case 1:
				offset = rep0
			case 2:
				offset = rep1
				rep1, rep0 = rep0, offset
			case 3:
				offset = rep2
				rep2, rep1, rep0 = rep1, rep0, offset
			default:
				offset = rep0 - 1
				if offset == 0 {
					return op, corrupt(len(src), "a match offset above zero")
				}
				rep2, rep1, rep0 = rep1, rep0, offset
			}
		}

		if litCount > litLen-lp {
			return op, corrupt(len(src), "as many literals as the sequences take")
		}
		if litCount+matchLen > end-op {
			return op, corrupt(len(src), "no more content than a block may hold")
		}
		if lp+litCount+16 <= len(lits) {
			for k := 0; k < litCount; k += 16 {
				copy16(out[op+k:], lits[lp+k:])
			}
		} else {
			copy(out[op:], lits[lp:lp+litCount])
		}
		op += litCount
		lp += litCount

		have := uint(op - base)
		if uint(offset) > have || uint(offset) > d.window {
			// Only the dictionary lies beyond the history, and only while the
			// frame's content is within its window (RFC 8878 5).
			if uint(offset) <= have || have > d.window || uint(offset)-have > uint(len(d.dict)) {
				return op, corrupt(len(src), "a match offset within the window and the content before it")
			}
			from := d.dict[len(d.dict)-int(uint(offset)-have):]
			c := copy(out[op:op+matchLen], from)
			op += c
			matchLen -= c
			if matchLen == 0 {
				continue
			}
			// The rest of the match starts where the content does.
		}
		from := op - int(offset)
		switch {
		case offset >= 16:
			for k := 0; k < matchLen; k += 16 {
				copy16(out[op+k:], out[from+k:])
			}
		case offset >= 8:
			for k := 0; k < matchLen; k += 8 {
				copy8(out[op+k:], out[from+k:])
			}
		default:
			// Each copy doubles the distance back to the pattern's start.
			m := out[from : op+matchLen]
			for k := int(offset); k < len(m); {
				k += copy(m[k:], m[:k])
			}
		}
		op += matchLen
	}
	if bitsLeft != 0 {
		return op, corrupt(len(src), "a sequences bitstream that ends with the last sequence")
	}
	d.rep = Repeats{rep0, rep1, rep2}
	rest := litLen - lp
	if rest > end-op {
		return op, corrupt(len(src), "no more content than a block may hold")
	}
	return op + copy(out[op:], lits[lp:litLen]), nil
}

func copy8(dst, src []byte) {
	binary.LittleEndian.PutUint64(dst, binary.LittleEndian.Uint64(src))
}

func copy16(dst, src []byte) {
	*(*[16]byte)(dst) = *(*[16]byte)(src)
}
