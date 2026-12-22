package bzip2

import (
	"encoding/binary"
	"io"
)

// bitReader reads most-significant-bit first from buf, refilled from r.
type bitReader struct {
	r    io.Reader // nil when buf holds all the input
	buf  []byte
	pos  int    // next byte of buf to load
	base int64  // input offset of buf[0]
	acc  uint64 // unread bits, left aligned; zero below them
	n    uint   // number of unread bits in acc
	err  error  // why no more input can be read; io.EOF at its end
}

// keep bytes before pos stay in the buffer over a refill, so that bytes loaded
// into acc and not used can be given back.
const keep = 8

// refill loads what it can from buf without reading from r.
func (b *bitReader) refill() {
	if b.pos+8 <= len(b.buf) {
		v := binary.BigEndian.Uint64(b.buf[b.pos:])
		take := (64 - b.n) >> 3 // whole bytes that fit
		if take == 0 {
			return
		}
		b.acc |= v >> (64 - 8*take) << (64 - 8*take - b.n)
		b.pos += int(take)
		b.n += 8 * take
		return
	}
	for b.n <= 56 && b.pos < len(b.buf) {
		b.acc |= uint64(b.buf[b.pos]) << (56 - b.n)
		b.pos++
		b.n += 8
	}
}

// fill makes at least want bits (at most 57) available, reading if it must. It
// reports whether it could.
func (b *bitReader) fill(want uint) bool {
	for {
		b.refill()
		if b.n >= want {
			return true
		}
		if !b.read() {
			return false
		}
	}
}

// read gets more bytes from r into buf.
func (b *bitReader) read() bool {
	if b.err != nil {
		return false
	}
	if b.r == nil {
		b.err = io.EOF
		return false
	}
	start := max(b.pos-keep, 0)
	n := copy(b.buf[:cap(b.buf)], b.buf[start:])
	b.base += int64(start)
	b.pos -= start
	b.buf = b.buf[:n]
	for empty := 0; ; empty++ {
		m, err := b.r.Read(b.buf[n:cap(b.buf)])
		b.buf = b.buf[:n+m]
		if err != nil {
			b.err = err
		}
		if m > 0 || err != nil {
			return m > 0
		}
		if empty == 100 {
			b.err = io.ErrNoProgress
			return false
		}
	}
}

// drop discards k bits, which must be available.
func (b *bitReader) drop(k uint) {
	b.acc <<= k
	b.n -= k
}

// bits reads k bits, 1 to 48.
func (b *bitReader) bits(k uint) (uint64, bool) {
	if b.n < k && !b.fill(k) {
		return 0, false
	}
	v := b.acc >> (64 - k)
	b.drop(k)
	return v, true
}

// bit reads one bit.
func (b *bitReader) bit() (uint32, bool) {
	if b.n == 0 && !b.fill(1) {
		return 0, false
	}
	v := uint32(b.acc >> 63)
	b.drop(1)
	return v, true
}

// offset is the number of input bytes used, a partly used one included.
func (b *bitReader) offset() int64 { return b.base + int64(b.pos) - int64(b.n/8) }

// align discards the bits up to the next byte boundary and returns the loaded
// bytes to the buffer.
func (b *bitReader) align() {
	b.pos -= int(b.n / 8)
	b.n, b.acc = 0, 0
}

// short is the error for input that ends, or fails, where expected is due.
func (b *bitReader) short(expected string) error {
	if b.err != nil && b.err != io.EOF && b.err != io.ErrUnexpectedEOF {
		return b.err
	}
	return truncatedError(b.base+int64(len(b.buf)), expected)
}
