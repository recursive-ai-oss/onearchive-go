package deflate

import (
	"encoding/binary"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

const (
	windowSize = fb.WindowSize
	maxMatch   = fb.MaxMatch
	wideMatch  = 65538 // the longest match of Deflate64
	inBufSize  = 32 << 10
	// headerReserve is more than the longest dynamic block header.
	headerReserve = 600
	// fastOut and fastIn are what one turn of the fast loop may write and read.
	fastOut = maxMatch + 16
	fastIn  = 16
)

// status is why the decoder returned.
type status uint8

const (
	stOK      status = iota // carry on
	stBlocked               // reading the source now would delay decoded output
	stFull                  // the output has no room for the next byte
	stEnd                   // the stream (inflate) or the input (units) ended
	stError                 // see inflater.err
)

type blockState uint8

const (
	blockHeader blockState = iota
	blockStored
	blockHuffman
)

// inflater decodes a Deflate stream into out[op:]. out[base:op] is the history
// of the current stream, preceded logically by dict.
type inflater struct {
	format string
	wide   bool // Deflate64

	// Input: In[IP:IEnd] is unread. With src nil, In is all there is.
	fb.Buffer
	src     io.Reader
	srcErr  error
	dropped int64 // bytes of input no longer in in
	buf     []byte

	out       []byte
	op, base  int
	delivered int // out[delivered:op] has not been handed to the caller
	dict      []byte

	state       blockState
	final       bool
	stored      int // bytes left of a stored block
	mlen, mdist int // match left to copy
	long        int // a length whose distance is still to be read; Deflate64
	decodeErr   error

	lit, dist []uint32 // tables of the current block
	dynLit    []uint32
	dynDist   []uint32
	clTab     []uint32
	lens      [fb.NumLit + fb.NumDist]uint8
}

func (d *inflater) resetInput(src io.Reader, b []byte) {
	d.src, d.srcErr, d.dropped = src, nil, 0
	d.B, d.NB, d.IP = 0, 0, 0
	if src == nil {
		d.In, d.IEnd = b, len(b)
		return
	}
	if d.buf == nil {
		d.buf = make([]byte, inBufSize)
	}
	d.In, d.IEnd = d.buf, 0
}

// resetStream starts a new Deflate stream at the next input byte, with an empty
// history that begins at out[op].
func (d *inflater) resetStream() {
	d.base, d.dict = d.op, nil
	d.state, d.final = blockHeader, false
	d.stored, d.mlen, d.mdist, d.long = 0, 0, 0, 0
}

// offset is the number of input bytes used so far.
func (d *inflater) offset() int64 { return d.dropped + int64(d.IP) - int64(d.NB/8) }

// inputEnd is the number of input bytes seen so far.
func (d *inflater) inputEnd() int64 { return d.dropped + int64(d.IEnd) }

func (d *inflater) fail(expected string) status {
	d.decodeErr = &core.FormatError{Format: d.format, Offset: d.offset(), Expected: expected}
	return stError
}

// failBack is fail for a field that started n bytes back.
func (d *inflater) failBack(n int, expected string) status {
	d.decodeErr = &core.FormatError{Format: d.format, Offset: d.offset() - int64(n), Expected: expected}
	return stError
}

// short reports input that ended where more was needed.
func (d *inflater) short(expected string) status {
	if d.srcErr != nil && d.srcErr != io.EOF {
		d.decodeErr = d.srcErr
	} else {
		d.decodeErr = &core.FormatError{Format: d.format, Offset: d.inputEnd(), Expected: expected, Err: io.ErrUnexpectedEOF}
	}
	return stError
}

// read gets more input from the source. It returns stOK when some arrived,
// stEnd when there is no more, and stBlocked rather than make decoded output
// wait for the source.
func (d *inflater) read() status {
	if d.src == nil || d.srcErr != nil {
		if d.srcErr != nil && d.srcErr != io.EOF {
			d.decodeErr = d.srcErr
			return stError
		}
		return stEnd
	}
	if d.op > d.delivered {
		return stBlocked
	}
	// Keep the last 8 bytes read: the bit buffer may give some of them back.
	if keep := d.IP - 8; keep > 0 {
		d.IEnd = copy(d.In, d.In[keep:d.IEnd])
		d.IP -= keep
		d.dropped += int64(keep)
	}
	for range 100 {
		n, err := d.src.Read(d.In[d.IEnd:])
		d.IEnd += n
		if err != nil {
			d.srcErr = err
		}
		if n > 0 {
			return stOK
		}
		if err != nil {
			return d.read()
		}
	}
	d.srcErr = io.ErrNoProgress
	return d.read()
}

// more adds at least one input byte to the bit buffer, which must have room.
func (d *inflater) more(expected string) status {
	if d.IP == d.IEnd {
		switch s := d.read(); s {
		case stOK:
		case stEnd:
			return d.short(expected)
		default:
			return s
		}
	}
	d.Fill()
	return stOK
}

// need fills the bit buffer to at least n bits.
func (d *inflater) need(n uint32, expected string) status {
	for d.NB < n {
		if s := d.more(expected); s != stOK {
			return s
		}
	}
	return stOK
}

// inflate decodes until the stream ends (stEnd), the output is full, the source
// would have to be read while output waits, or an error.
func (d *inflater) inflate() status {
	for {
		var s status
		switch d.state {
		case blockHeader:
			if d.final {
				return stEnd
			}
			s = d.header()
		case blockStored:
			s = d.storedData()
		default:
			s = d.huffman()
		}
		if s != stOK {
			return s
		}
	}
}

func (d *inflater) header() status {
	// A header is read in one go, so give up waiting output first unless the
	// whole of the longest one is at hand.
	if d.src != nil && d.srcErr == nil && d.op > d.delivered && d.Buffered() < headerReserve {
		return stBlocked
	}
	if s := d.need(3, "a block header"); s != stOK {
		return s
	}
	h := d.Take(3)
	d.final = h&1 != 0
	switch h >> 1 {
	case 0:
		// RFC 1951 3.2.4.
		d.Take(d.NB & 7)
		if s := d.need(32, "a stored block length"); s != stOK {
			return s
		}
		n, nn := d.Take(16), d.Take(16)
		if n != nn^0xFFFF {
			return d.fail("a stored block length and its complement")
		}
		d.Align()
		d.stored, d.state = int(n), blockStored
	case 1:
		d.lit, d.dist, d.state = fb.FixedLit, fb.FixedDist, blockHuffman
		if d.wide {
			d.lit, d.dist = fb.FixedLit64, fb.FixedDist64
		}
	case 2:
		if s := d.dynamic(); s != stOK {
			return s
		}
		d.lit, d.dist, d.state = d.dynLit, d.dynDist, blockHuffman
	default:
		return d.fail("a block type below 3")
	}
	return stOK
}

func (d *inflater) storedData() status {
	for d.stored > 0 {
		if d.IP == d.IEnd {
			switch s := d.read(); s {
			case stOK:
			case stEnd:
				return d.short("stored data")
			default:
				return s
			}
		}
		if d.op == len(d.out) {
			return stFull
		}
		n := copy(d.out[d.op:], d.In[d.IP:d.IP+min(d.stored, d.IEnd-d.IP)])
		d.op += n
		d.IP += n
		d.stored -= n
	}
	d.state = blockHeader
	return stOK
}

// dynamic reads the tables of a dynamic block (RFC 1951 3.2.7).
func (d *inflater) dynamic() status {
	const what = "a dynamic block header"
	if s := d.need(14, what); s != stOK {
		return s
	}
	hlit := int(d.Take(5)) + 257
	hdist := int(d.Take(5)) + 1
	hclen := int(d.Take(4)) + 4
	maxLit, maxDist, litAlpha, distAlpha := 286, 30, fb.AlphaLit, fb.AlphaDist
	if d.wide {
		// What 7-Zip accepts; 286 and 287 fail only if decoded.
		maxLit, maxDist, litAlpha, distAlpha = fb.NumLit, fb.NumDist, fb.AlphaLit64, fb.AlphaDist64
	}
	if hlit > maxLit || hdist > maxDist {
		return d.fail("at most 286 literal and 30 distance codes")
	}
	var cl [fb.NumCL]uint8
	for i := range hclen {
		if s := d.need(3, what); s != stOK {
			return s
		}
		cl[fb.CLOrder[i]] = uint8(d.Take(3))
	}
	var ok bool
	if d.clTab, ok = fb.BuildTable(d.clTab, cl[:], fb.CLBits, fb.AlphaCL); !ok {
		return d.fail("a complete code length code")
	}
	total := hlit + hdist
	lens := d.lens[:total]
	for n := 0; n < total; {
		e := d.clTab[d.B&(1<<fb.CLBits-1)]
		if e&fb.EntExcept != 0 || e&63 > d.NB {
			if d.NB >= fb.CLBits {
				return d.fail("a code length symbol")
			}
			if s := d.more(what); s != stOK {
				return s
			}
			continue
		}
		d.Take(e & 63)
		sym := e >> 16
		if sym < 16 {
			lens[n] = uint8(sym)
			n++
			continue
		}
		var v uint8
		extra, rep := uint32(7), 11
		switch sym {
		case 16:
			if n == 0 {
				return d.fail("a previous code length to repeat")
			}
			v, extra, rep = lens[n-1], 2, 3
		case 17:
			extra, rep = 3, 3
		}
		if s := d.need(extra, what); s != stOK {
			return s
		}
		rep += int(d.Take(extra))
		// RFC 1951 3.2.7: a repeat may cross from literal to distance lengths,
		// but not past both.
		if rep > total-n {
			return d.fail("a repeat inside the code lengths")
		}
		for range rep {
			lens[n] = v
			n++
		}
	}
	if lens[256] == 0 {
		return d.fail("a code for the end of block symbol")
	}
	if d.dynLit, ok = fb.BuildTable(d.dynLit, lens[:hlit], fb.LitBits, litAlpha); !ok {
		return d.fail("a literal and length code that is neither over-subscribed nor incomplete")
	}
	if d.dynDist, ok = fb.BuildTable(d.dynDist, lens[hlit:], fb.DistBits, distAlpha); !ok {
		return d.fail("a distance code that is neither over-subscribed nor incomplete")
	}
	return stOK
}

// copyMatch copies as much of the pending match as fits.
func (d *inflater) copyMatch() status {
	for d.mlen > 0 {
		if d.op == len(d.out) {
			return stFull
		}
		if back := d.mdist - (d.op - d.base); back > 0 {
			// The match starts in the preset dictionary.
			if back > len(d.dict) {
				return d.fail("a distance inside the data decoded so far")
			}
			from := d.dict[len(d.dict)-back:]
			n := copy(d.out[d.op:], from[:min(d.mlen, back)])
			d.op += n
			d.mlen -= n
			continue
		}
		// Copying from a fixed start doubles the repeated span each time.
		from := d.op - d.mdist
		end := d.op + min(d.mlen, len(d.out)-d.op)
		d.mlen -= end - d.op
		for d.op < end {
			d.op += copy(d.out[d.op:end], d.out[from:d.op])
		}
	}
	return stOK
}

// huffman decodes a compressed block: one careful step at a time, and through
// fast while there is room on both sides.
func (d *inflater) huffman() status {
	for {
		if d.mlen > 0 {
			if s := d.copyMatch(); s != stOK {
				return s
			}
		}
		if d.long > 0 {
			if s := d.distance(); s != stOK {
				return s
			}
			continue
		}
		if d.IEnd-d.IP >= fastIn && len(d.out)-d.op >= fastOut {
			switch d.fast() {
			case fastEnd:
				d.state = blockHeader
				return stOK
			case fastMatch:
				continue
			case fastBad:
				return d.fail("a valid code")
			}
		}
		// One symbol. Nothing is consumed until all its bits are in.
		lit := d.lit
		e := lit[d.B&(1<<fb.LitBits-1)]
		n := uint32(0)
		if e&fb.EntLink != 0 {
			n = fb.LitBits
			e = lit[e>>16+uint32(d.B>>fb.LitBits)&(1<<(e>>8&15)-1)]
		}
		total := n + e&63
		bad := e&(fb.EntExcept|fb.EntEnd) == fb.EntExcept
		if bad || total > d.NB {
			if bad && d.NB >= fb.MaxBits {
				return d.fail("a literal or length code")
			}
			if s := d.more("a literal or length code"); s != stOK {
				return s
			}
			continue
		}
		switch {
		case e&fb.EntLiteral != 0:
			if d.op == len(d.out) {
				return stFull
			}
			d.out[d.op] = byte(e >> 16)
			d.op++
			d.Take(total)
		case e&fb.EntEnd != 0:
			d.Take(total)
			d.state = blockHeader
			return stOK
		default:
			b := d.B >> (n & 63)
			length := int(e>>16) + int(uint32(b&(1<<(e&63)-1))>>(e>>8&15))
			if total > 27 {
				// Only Deflate64's long length: with its distance it
				// can be more than the bit buffer is sure to hold.
				d.Take(total)
				d.long = length
				continue
			}
			b = d.B >> (total & 63)
			de := d.dist[b&(1<<fb.DistBits-1)]
			dn := uint32(0)
			if de&fb.EntLink != 0 {
				dn = fb.DistBits
				de = d.dist[de>>16+uint32(b>>fb.DistBits)&(1<<(de>>8&15)-1)]
			}
			dtotal := dn + de&63
			if de&fb.EntExcept != 0 || total+dtotal > d.NB {
				if de&fb.EntExcept != 0 && d.NB >= total+fb.MaxBits {
					return d.fail("a distance code")
				}
				if s := d.more("a distance code"); s != stOK {
					return s
				}
				continue
			}
			b >>= dn & 63
			d.mdist = int(de>>16) + int(uint32(b&(1<<(de&63)-1))>>(de>>8&15))
			d.mlen = length
			d.Take(total + dtotal)
			if d.mdist > d.op-d.base+len(d.dict) {
				return d.fail("a distance inside the data decoded so far")
			}
		}
	}
}

// distance reads the distance of the length in d.long, and makes the match
// pending.
func (d *inflater) distance() status {
	for {
		de := d.dist[d.B&(1<<fb.DistBits-1)]
		n := uint32(0)
		if de&fb.EntLink != 0 {
			n = fb.DistBits
			de = d.dist[de>>16+uint32(d.B>>fb.DistBits)&(1<<(de>>8&15)-1)]
		}
		total := n + de&63
		if de&fb.EntExcept != 0 || total > d.NB {
			if de&fb.EntExcept != 0 && d.NB >= fb.MaxBits {
				return d.fail("a distance code")
			}
			if s := d.more("a distance code"); s != stOK {
				return s
			}
			continue
		}
		b := d.B >> (n & 63)
		d.mdist = int(de>>16) + int(uint32(b&(1<<(de&63)-1))>>(de>>8&15))
		d.mlen, d.long = d.long, 0
		d.Take(total)
		if d.mdist > d.op-d.base+len(d.dict) {
			return d.fail("a distance inside the data decoded so far")
		}
		return stOK
	}
}

type fastResult uint8

const (
	fastMore  fastResult = iota // near the end of input or output
	fastEnd                     // end of block
	fastMatch                   // a match is pending in mlen, mdist
	fastBad
)

// fast is the inner loop: it needs no bounds tests of its own while fastIn
// input and fastOut output bytes remain.
//
// e is always the entry of the next symbol, looked up before the work that does
// not depend on it, so that the two overlap. Only the low six bits of nb count:
// whole entries are subtracted from it, which saves masking them.
func (d *inflater) fast() (res fastResult) {
	in := d.In[:d.IEnd]
	out := d.out
	lit := (*[1 << fb.LitBits]uint32)(d.lit)
	dist := (*[1 << fb.DistBits]uint32)(d.dist)
	litAll, distAll := d.lit, d.dist
	b, nb, ip, op, base := d.B, d.NB, d.IP, d.op, d.base
	inLast, outLast := len(in)-fastIn, len(out)-fastOut

	if ip < 0 || ip > inLast || op < 0 || op > outLast {
		return fastMore
	}
	b |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
	ip += int((63 - nb&63) >> 3)
	nb |= 56
	e := lit[b&(1<<fb.LitBits-1)]

	for {
		if e&fb.EntLiteral != 0 {
			// Up to three literals from one filling of b.
			out[op] = byte(e >> 16)
			op++
			b >>= e & 63
			nb -= e
			if e = lit[b&(1<<fb.LitBits-1)]; e&fb.EntLiteral != 0 {
				out[op] = byte(e >> 16)
				op++
				b >>= e & 63
				nb -= e
				if e = lit[b&(1<<fb.LitBits-1)]; e&fb.EntLiteral != 0 {
					out[op] = byte(e >> 16)
					op++
					b >>= e & 63
					nb -= e
					e = lit[b&(1<<fb.LitBits-1)]
				}
			}
			if ip > inLast || op > outLast {
				break
			}
			// Filling b leaves the bits that e was looked up with alone.
			b |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
			ip += int((63 - nb&63) >> 3)
			nb |= 56
			continue
		}
		if e&fb.EntExcept != 0 {
			if e&fb.EntLink != 0 {
				b >>= fb.LitBits
				nb -= fb.LitBits
				e = litAll[e>>16+uint32(b)&(1<<(e>>8&15)-1)]
			}
			if e&fb.EntLiteral != 0 {
				out[op] = byte(e >> 16)
				op++
				b >>= e & 63
				nb -= e
				if ip > inLast || op > outLast {
					break
				}
				b |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
				ip += int((63 - nb&63) >> 3)
				nb |= 56
				e = lit[b&(1<<fb.LitBits-1)]
				continue
			}
			if e&fb.EntExcept != 0 {
				if e&fb.EntEnd == 0 {
					res = fastBad
					break
				}
				b >>= e & 63
				nb -= e
				res = fastEnd
				break
			}
		}
		length := int(e>>16) + int(uint32(b&(1<<(e&63)-1))>>(e>>8&15))
		b >>= e & 63
		nb -= e
		// At least 36 bits are left and a distance takes at most 28, except
		// after Deflate64's long length, which needs the buffer filled again.
		if nb&63 < 29 {
			b |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
			ip += int((63 - nb&63) >> 3)
			nb |= 56
		}
		de := dist[b&(1<<fb.DistBits-1)]
		if de&fb.EntExcept != 0 {
			if de&fb.EntLink == 0 {
				res = fastBad
				break
			}
			b >>= fb.DistBits
			nb -= fb.DistBits
			de = distAll[de>>16+uint32(b)&(1<<(de>>8&15)-1)]
			if de&fb.EntExcept != 0 {
				res = fastBad
				break
			}
		}
		back := int(de>>16) + int(uint32(b&(1<<(de&63)-1))>>(de>>8&15))
		b >>= de & 63
		nb -= de
		if back > op-base || length > maxMatch {
			d.mlen, d.mdist = length, back
			res = fastMatch // from the dictionary, long, or an error
			break
		}
		at := op
		op += length
		more := ip <= inLast && op <= outLast
		if more {
			b |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
			ip += int((63 - nb&63) >> 3)
			nb |= 56
			e = lit[b&(1<<fb.LitBits-1)]
		}

		// The copy writes in whole words, up to 15 bytes past the match: there
		// is room for fastOut bytes at at. Most matches are no longer than 16,
		// so that many are copied without asking.
		to := (*[fastOut]byte)(out[at:])
		switch {
		case back >= 8:
			from := (*[fastOut]byte)(out[at-back:])
			binary.LittleEndian.PutUint64(to[0:8], binary.LittleEndian.Uint64(from[0:8]))
			binary.LittleEndian.PutUint64(to[8:16], binary.LittleEndian.Uint64(from[8:16]))
			for i := 16; i < length; i += 8 {
				binary.LittleEndian.PutUint64(to[i:], binary.LittleEndian.Uint64(from[i:]))
			}
		case back == 1:
			v := uint64(out[at-1]) * 0x0101010101010101
			binary.LittleEndian.PutUint64(to[0:8], v)
			binary.LittleEndian.PutUint64(to[8:16], v)
			for i := 16; i < length; i += 8 {
				binary.LittleEndian.PutUint64(to[i:], v)
			}
		default:
			// Each word read holds back bytes that are already right, so each
			// step of back makes that many more.
			from := (*[fastOut]byte)(out[at-back:])
			for i := 0; i < length; i += back {
				binary.LittleEndian.PutUint64(to[i:], binary.LittleEndian.Uint64(from[i:]))
			}
		}
		if !more {
			break
		}
	}
	// The careful path relies on the bits above nb being zero.
	nb &= 63
	d.B, d.NB, d.IP, d.op = b&(1<<nb-1), nb, ip, op
	return res
}
