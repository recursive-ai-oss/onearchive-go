// Two range coders, both public domain: that of 7z, from Ppmd7Dec.c and
// Ppmd7Enc.c of the LZMA SDK (Igor Pavlov), and Dmitry Subbotin's carry-less
// coder (1999), from Coder.hpp of Dmitry Shkarin's PPMd var.I rev. 1.

package ppmd

import "io"

// source is the compressed input of a decoder.
type source struct {
	r        io.Reader // nil for input held whole in buf
	buf      []byte
	pos, end int
	before   int64 // input consumed before buf
	err      error // the first error of r
	overrun  bool  // a byte was wanted after the end of the input
}

func (s *source) next() byte {
	if s.pos < s.end {
		c := s.buf[s.pos]
		s.pos++
		return c
	}
	return s.fill()
}

func (s *source) fill() byte {
	if s.r != nil {
		s.before += int64(s.end)
		s.pos, s.end = 0, 0
		for tries := 0; s.err == nil; tries++ {
			n, err := s.r.Read(s.buf)
			s.err = err
			if n > 0 {
				s.pos, s.end = 1, n
				return s.buf[0]
			}
			if err == nil && tries == 100 {
				s.err = io.ErrNoProgress
			}
		}
	}
	s.overrun = true
	return 0
}

func (s *source) offset() int64 { return s.before + int64(s.pos) }

// Variant H uses the range coder of 7z: the encoder propagates carries, and its
// output starts with a zero byte.
const top = 1 << 24

type rangeDecH struct {
	in        *source
	rng, code uint32
}

// start reads the 5 bytes a stream begins with and reports whether they can.
func (d *rangeDecH) start() bool {
	first := d.in.next()
	d.rng, d.code = 0xFFFFFFFF, 0
	for range 4 {
		d.code = d.code<<8 | uint32(d.in.next())
	}
	return first == 0 && d.code != 0xFFFFFFFF
}

func (d *rangeDecH) normalize() {
	if d.rng < top {
		d.code = d.code<<8 | uint32(d.in.next())
		d.rng <<= 8
		if d.rng < top {
			d.code = d.code<<8 | uint32(d.in.next())
			d.rng <<= 8
		}
	}
}

// threshold returns where the code lies in total; false if total does not fit
// the range, which only damaged data can cause.
func (d *rangeDecH) threshold(total uint32) (uint32, bool) {
	if total == 0 || d.rng < total {
		return 0, false
	}
	d.rng /= total
	return d.code / d.rng, true
}

func (d *rangeDecH) decode(start, size uint32) {
	d.code -= start * d.rng
	d.rng *= size
}

type rangeEncH struct {
	out     []byte
	low     uint64
	pending uint64 // bytes held back while a carry may still reach them
	rng     uint32
	cache   byte
}

func (e *rangeEncH) start() {
	e.low, e.rng, e.cache, e.pending = 0, 0xFFFFFFFF, 0, 1
}

func (e *rangeEncH) shiftLow() {
	if uint32(e.low) < 0xFF000000 || e.low>>32 != 0 {
		c, carry := e.cache, byte(e.low>>32)
		for {
			e.out = append(e.out, c+carry)
			c = 0xFF
			e.pending--
			if e.pending == 0 {
				break
			}
		}
		e.cache = byte(uint32(e.low) >> 24)
	}
	e.pending++
	e.low = uint64(uint32(e.low) << 8)
}

func (e *rangeEncH) normalize() {
	if e.rng < top {
		e.rng <<= 8
		e.shiftLow()
		if e.rng < top {
			e.rng <<= 8
			e.shiftLow()
		}
	}
}

// encode codes the interval [start, start+size) of the total the range has been
// divided by.
func (e *rangeEncH) encode(start, size uint32) {
	e.low += uint64(start) * uint64(e.rng)
	e.rng *= size
}

func (e *rangeEncH) flush() {
	for range 5 {
		e.shiftLow()
	}
}

// Variant I uses Subbotin's carry-less range coder: when the range straddles a
// byte boundary for too long it is cut short instead of carrying.
const bottom = 1 << 15

type rangeDecI struct {
	in             *source
	low, rng, code uint32
}

func (d *rangeDecI) start() {
	d.low, d.code, d.rng = 0, 0, 0xFFFFFFFF
	for range 4 {
		d.code = d.code<<8 | uint32(d.in.next())
	}
}

// threshold divides the range by total and returns where the code lies; false
// if the result is outside total, which only damaged data can cause.
func (d *rangeDecI) threshold(total uint32) (uint32, bool) {
	if total == 0 || d.rng < total {
		return 0, false
	}
	d.rng /= total
	count := (d.code - d.low) / d.rng
	return count, count < total
}

func (d *rangeDecI) decode(start, size uint32) {
	d.low += start * d.rng
	d.rng *= size
}

func (d *rangeDecI) normalize() {
	for {
		if d.low^(d.low+d.rng) >= top {
			if d.rng >= bottom {
				return
			}
			d.rng = -d.low & (bottom - 1)
		}
		d.code = d.code<<8 | uint32(d.in.next())
		d.rng <<= 8
		d.low <<= 8
		if d.rng == 0 {
			// No valid stream empties the range; decode reports the next
			// threshold as damage.
			return
		}
	}
}

type rangeEncI struct {
	out      []byte
	low, rng uint32
}

func (e *rangeEncI) start() { e.low, e.rng = 0, 0xFFFFFFFF }

// encode codes [start, start+size) of the total the range has been divided by.
func (e *rangeEncI) encode(start, size uint32) {
	e.low += start * e.rng
	e.rng *= size
}

func (e *rangeEncI) normalize() {
	for {
		if e.low^(e.low+e.rng) >= top {
			if e.rng >= bottom {
				return
			}
			e.rng = -e.low & (bottom - 1)
		}
		e.out = append(e.out, byte(e.low>>24))
		e.rng <<= 8
		e.low <<= 8
		if e.rng == 0 {
			return
		}
	}
}

func (e *rangeEncI) flush() {
	for range 4 {
		e.out = append(e.out, byte(e.low>>24))
		e.low <<= 8
	}
}
