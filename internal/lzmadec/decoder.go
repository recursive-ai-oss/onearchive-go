package lzmadec

import (
	"encoding/binary"
	"io"
	"math"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	// step bounds the output of one Next, so that the meter is consulted and
	// the caller served while a long stream is decoded.
	step      = 1 << 16
	minDict   = 1 << 12
	minWindow = 1 << 16
)

// Decoder decodes one LZMA stream or one LZMA2 chunk sequence from an Input.
// The zero value is ready for StartLZMA or StartLZMA2 and can be started any
// number of times; it keeps its buffers.
//
// The window is either a ring as large as the dictionary, grown as data
// arrives, or, after SetOutput, the output itself.
type Decoder struct {
	in     *Input
	meter  *core.Meter
	format string
	err    error

	buf    []byte // the window; buf[pos] is written next
	store  []byte // the ring's storage, kept between streams
	pos    int
	oneOff bool  // buf is the output and never wraps
	first  int   // where the output of a one-off decode starts
	ring   int   // length at which the ring wraps
	hint   int64 // compressed size, to size a one-off output

	model               model
	lit                 []uint16
	lc, lpMask, pbMask  uint32
	state               uint32
	rep0, rep1          uint32
	rep2, rep3          uint32
	rng, code           uint32
	prev                byte
	pending             int   // rest of a match that did not fit
	held                bool  // the literal in prev did not fit
	from                int   // where this call of Next started writing
	hist                int64 // bytes since the dictionary was reset
	dictSize            uint32
	remaining           int64 // to the declared size; -1 if there is none
	started             bool  // the range decoder of an LZMA stream is set up
	lzma2               bool
	needDict, needProps bool
	needState           bool
	chunk               []byte // unused data of the current chunk
	left                int    // output still due from the current chunk
	stored              bool
}

func (d *Decoder) start(in *Input, meter *core.Meter, format string, dictSize uint32) {
	d.in, d.meter, d.format, d.err = in, meter, format, nil
	d.dictSize = max(dictSize, minDict)
	d.ring = int(min(int64(d.dictSize), math.MaxInt))
	d.pos, d.oneOff, d.first = 0, false, 0
	d.buf = d.store[:min(cap(d.store), d.ring)]
	d.hist, d.pending, d.held, d.prev, d.left, d.chunk = 0, 0, false, 0, 0, nil
	d.started, d.lzma2, d.remaining = false, false, -1
}

// StartLZMA prepares for a raw LZMA stream that begins at the next byte of in.
// The properties must be in range. size is the uncompressed size, or -1 for a
// stream that ends with a marker. meter counts the output.
func (d *Decoder) StartLZMA(in *Input, meter *core.Meter, format string, lc, lp, pb int, dictSize uint32, size int64) {
	d.start(in, meter, format, dictSize)
	d.setProperties(lc, lp, pb)
	d.resetState()
	if size >= 0 {
		d.remaining = size
		// No distance can reach past the data.
		d.ring = int(min(int64(d.ring), max(size, minDict)))
		d.buf = d.buf[:min(len(d.buf), d.ring)]
	}
}

// StartLZMA2 prepares for LZMA2 chunks that begin at the next byte of in.
func (d *Decoder) StartLZMA2(in *Input, meter *core.Meter, format string, dictSize uint32) {
	d.start(in, meter, format, dictSize)
	d.lzma2, d.needDict, d.needProps, d.needState = true, true, true, true
}

// SetOutput makes a started Decoder append to dst instead of using a window of
// its own. inputSize, if known, sizes the first allocation. Output returns the
// result.
func (d *Decoder) SetOutput(dst []byte, inputSize int) {
	d.oneOff, d.first, d.pos = true, len(dst), len(dst)
	d.buf = dst[:cap(dst)]
	d.hint = int64(inputSize)
}

// Output returns dst of SetOutput with the data decoded so far appended.
func (d *Decoder) Output() []byte { return d.buf[:d.pos] }

// Release drops the references to the caller's data.
func (d *Decoder) Release() {
	d.in, d.meter, d.chunk, d.err = nil, nil, nil, nil
	if d.oneOff {
		d.buf, d.oneOff = nil, false
	}
}

func (d *Decoder) setProperties(lc, lp, pb int) {
	d.lc, d.lpMask, d.pbMask = uint32(lc), 1<<lp-1, 1<<pb-1
	n := 0x300 << (lc + lp)
	if cap(d.lit) < n {
		d.lit = make([]uint16, n)
	}
	d.lit = d.lit[:n]
}

func (d *Decoder) resetState() {
	d.model.init()
	initProbs(d.lit)
	d.state, d.rep0, d.rep1, d.rep2, d.rep3, d.pending = 0, 0, 0, 0, 0, 0
}

// makeRoom grows or wraps a full window. It is called before output is written
// in a call of Next, so nothing of the call is lost by wrapping.
func (d *Decoder) makeRoom() {
	if d.pos < len(d.buf) {
		return
	}
	due := d.remaining
	if d.lzma2 {
		due = -1
	}
	if due == 0 {
		return // only the end is left
	}
	room := d.meter.Room()
	if d.oneOff {
		want := max(int64(d.pos-d.first), minWindow)
		if d.pos == d.first {
			want = max(want, 16*min(d.hint, 1<<22))
		}
		if due > 0 {
			want = min(want, due)
		}
		if room < want {
			want = max(room, 1)
		}
		want = min(want, int64(math.MaxInt-d.pos))
		buf := make([]byte, d.pos+int(want))
		copy(buf, d.buf[:d.pos])
		d.buf = buf
		return
	}
	if len(d.buf) >= d.ring {
		d.pos, d.from = 0, 0
		return
	}
	n := int(min(int64(d.ring), max(2*int64(len(d.buf)), minWindow)))
	if cap(d.store) < n {
		s := make([]byte, n)
		copy(s, d.buf[:d.pos])
		d.store = s
	}
	d.buf = d.store[:n]
}

// Next decodes more data and returns it: a part of the window, valid until the
// next call. After the last data it returns io.EOF. It returns what it has
// before waiting for input.
func (d *Decoder) Next() ([]byte, error) {
	if d.err != nil {
		return nil, d.err
	}
	d.from = d.pos
	if d.lzma2 {
		d.err = d.stepLZMA2()
	} else {
		d.err = d.stepLZMA()
	}
	if n := d.pos - d.from; n > 0 {
		if err := d.meter.Add(n, d.in.Offset()); err != nil {
			d.err = err
			return nil, err
		}
		return d.buf[d.from:d.pos], nil
	}
	return nil, d.err
}

func (d *Decoder) invalid(expected string) error {
	return &core.FormatError{Format: d.format, Offset: d.in.Offset(), Expected: expected}
}

func (d *Decoder) truncated(expected string) error {
	if err := d.in.Err(); err != nil {
		return err
	}
	return &core.FormatError{Format: d.format, Offset: d.in.Offset() + int64(len(d.in.Bytes())),
		Expected: expected, Err: io.ErrUnexpectedEOF}
}

// fail turns a status that is always an error into one.
func (d *Decoder) fail(st status) error {
	switch st {
	case stDistance:
		return d.invalid("a match distance within the data and the dictionary")
	case stLength:
		return d.invalid("a match that ends within the declared size")
	case stMarker:
		return d.invalid("no end marker inside a chunk")
	}
	return d.truncated("more compressed data")
}

// bound sets the limit of a run. due is the output left before the declared end
// of the data, or -1; from is where this call of Next started writing.
func (d *Decoder) bound(due int64) run {
	p := run{limit: len(d.buf), end: math.MaxInt64}
	if due >= 0 {
		p.end = d.hist + min(due, math.MaxInt64-d.hist)
	}
	if room := d.meter.Room() - int64(d.pos-d.from); room <= int64(p.limit-d.pos) {
		p.limit, p.hard = d.pos+int(room), true
	}
	if due >= 0 && due <= int64(p.limit-d.pos) {
		p.limit, p.hard, p.sized = d.pos+int(due), true, true
	}
	if p.limit-d.pos > step {
		p.limit, p.hard, p.sized = d.pos+step, false, false
	}
	p.soft = d.oneOff && d.pos == len(d.buf) && !p.hard
	return p
}

// startRange reads the five bytes that begin the range coder's data.
func (d *Decoder) startRange(b []byte) error {
	if b[0] != 0 {
		return d.invalid("a zero byte at the start of the range coder data")
	}
	d.rng, d.code = 0xFFFFFFFF, binary.BigEndian.Uint32(b[1:])
	return nil
}

func (d *Decoder) stepLZMA() error {
	// An output that is exactly full may only need the end marker read.
	if !d.oneOff || d.remaining >= 0 || d.held || d.pending > 0 {
		d.makeRoom()
	}
	if !d.started {
		if !d.in.Fill(5) {
			return d.truncated("the first bytes of the range coder data")
		}
		if err := d.startRange(d.in.Bytes()); err != nil {
			return err
		}
		d.in.Advance(5)
		d.started = true
	}
	for {
		if len(d.in.Bytes()) < margin && !d.in.Ended() {
			if d.pos > d.from {
				return nil
			}
			d.in.Fill(margin)
		}
		p := d.bound(d.remaining)
		p.in, p.final = d.in.Bytes(), d.in.Ended()
		before := d.hist
		st, used := d.decode(p)
		d.in.Advance(used)
		if d.remaining >= 0 {
			d.remaining -= d.hist - before
		}
		switch st {
		case stNeedInput:
		case stFull:
			return nil
		case stEnd:
			return io.EOF
		case stMarker:
			if d.remaining > 0 {
				return d.invalid("the declared size before the end marker")
			}
			if d.code != 0 {
				return d.invalid("a finished range coder at the end marker")
			}
			return io.EOF
		case stOver:
			if p.sized {
				return d.invalid("the end of the data at its declared size")
			}
			return d.meter.Add(d.pos-d.from+1, d.in.Offset())
		default:
			return d.fail(st)
		}
	}
}

// Chunks of LZMA2: a control byte, then for 1 and 2 a 16-bit size and stored
// bytes, and from 0x80 the two sizes, for some a properties byte, and LZMA
// data. Bits 5 and 6 say how much is reset.
func (d *Decoder) chunkHeader() error {
	if !d.in.Fill(1) {
		return d.truncated("a chunk or the end byte")
	}
	control := d.in.Bytes()[0]
	switch {
	case control == 0:
		d.in.Advance(1)
		return io.EOF
	case control > 2 && control < 0x80:
		return d.invalid("a chunk control byte")
	}
	header := 3
	if control >= 0x80 {
		header = 5
		if control >= 0xC0 {
			header = 6
		}
	}
	if !d.in.Fill(header) {
		return d.truncated("a chunk header")
	}
	h := d.in.Bytes()
	data := int(binary.BigEndian.Uint16(h[1:])) + 1
	d.stored = control < 0x80
	mode := int(control >> 5 & 3)
	if d.stored {
		d.left = data
	} else {
		d.left = int(control&0x1F)<<16 + data
		data = int(binary.BigEndian.Uint16(h[3:])) + 1
	}
	if control == 1 || control >= 0xE0 {
		d.hist, d.prev, d.needDict, d.needProps = 0, 0, false, true
	} else if d.needDict {
		return d.invalid("a dictionary reset in the first chunk")
	}
	if !d.stored {
		if mode >= 2 {
			b := h[5]
			if b >= 9*5*5 {
				return d.invalid("a properties byte below 225")
			}
			lc, lp, pb := int(b%9), int(b/9%5), int(b/45)
			if lc+lp > 4 {
				return d.invalid("lc + lp of at most 4")
			}
			d.setProperties(lc, lp, pb)
			d.needProps = false
		} else if d.needProps {
			return d.invalid("properties in the first LZMA chunk after a dictionary reset")
		}
		if mode == 0 && d.needState {
			return d.invalid("a state reset after a stored chunk")
		}
		if mode >= 1 {
			d.resetState()
		}
	}
	d.needState = d.stored
	if !d.in.Fill(header + data) {
		return d.truncated("the data of a chunk")
	}
	d.chunk = d.in.Bytes()[header : header+data]
	if !d.stored {
		if len(d.chunk) < 5 {
			return d.invalid("a chunk of at least 5 bytes of range coder data")
		}
		if err := d.startRange(d.chunk); err != nil {
			return err
		}
		d.chunk = d.chunk[5:]
	}
	d.in.Advance(header + data)
	return nil
}

func (d *Decoder) stepLZMA2() error {
	for {
		if d.left == 0 {
			if d.pos > d.from {
				// Serve the caller before waiting for the next chunk.
				return nil
			}
			if err := d.chunkHeader(); err != nil {
				return err
			}
		}
		d.makeRoom()
		p := d.bound(int64(d.left))
		if d.stored {
			n := min(p.limit-d.pos, d.left)
			if n == 0 {
				return d.meter.Add(d.pos-d.from+1, d.in.Offset())
			}
			copy(d.buf[d.pos:d.pos+n], d.chunk)
			d.chunk = d.chunk[n:]
			d.prev = d.buf[d.pos+n-1]
			d.pos, d.hist, d.left = d.pos+n, d.hist+int64(n), d.left-n
			return nil
		}
		p.in, p.final = d.chunk, true
		before := d.hist
		st, used := d.decode(p)
		d.chunk = d.chunk[used:]
		d.left -= int(d.hist - before)
		switch st {
		case stFull:
			return nil
		case stEnd:
			if len(d.chunk) != 0 {
				return d.invalid("a chunk whose data ends with its output")
			}
			if d.pos > d.from {
				return nil
			}
		case stOver:
			if p.sized {
				return d.invalid("the end of a chunk at its declared size")
			}
			return d.meter.Add(d.pos-d.from+1, d.in.Offset())
		case stTruncated:
			return d.invalid("a chunk with all of its data")
		default:
			return d.fail(st)
		}
	}
}
