package lzmacore

import (
	"encoding/binary"
	"fmt"
	"io"
)

// RangeDecoder is the range coder of the LZMA specification, reading: it reads
// back what a RangeEncoder wrote, given the same calls in the same order and
// probabilities that started the same. A method fails once the data has run
// out; what it then returns means nothing.
type RangeDecoder struct {
	r  rangeDecoder
	in []byte
}

// NewRangeDecoder returns a decoder of data, which begins with the stream's
// first byte. It fails unless there are five bytes and the first is zero.
func NewRangeDecoder(data []byte) (*RangeDecoder, error) {
	d := new(RangeDecoder)
	if err := d.Reset(data); err != nil {
		return nil, err
	}
	return d, nil
}

// Reset starts over on data, as NewRangeDecoder does.
func (d *RangeDecoder) Reset(data []byte) error {
	*d = RangeDecoder{}
	if len(data) < 5 || data[0] != 0 {
		return &FormatError{Format: "lzma", Expected: "five bytes of range coder data beginning with zero"}
	}
	d.r = rangeDecoder{rng: 0xFFFFFFFF, code: binary.BigEndian.Uint32(data[1:]), ip: 5}
	d.in = data
	return nil
}

func (d *RangeDecoder) check() error {
	if d.r.ip > len(d.in) || d.in == nil {
		return &FormatError{Format: "lzma", Offset: int64(len(d.in)), Expected: "more range coder data",
			Err: io.ErrUnexpectedEOF}
	}
	return nil
}

// Bit decodes a bit with the probability at p, between 1 and 2047, and adapts
// it.
func (d *RangeDecoder) Bit(p *uint16) (uint32, error) {
	var b uint32
	d.r, b = d.r.bit(p)
	d.r = d.r.normalize(d.in)
	return b, d.check()
}

// DirectBits decodes n bits of even odds, at most 32, high first.
func (d *RangeDecoder) DirectBits(n int) (uint32, error) {
	var v uint32
	d.r, v = d.r.direct(d.in, uint32(max(min(n, 32), 0)))
	return v, d.check()
}

// Tree decodes a value of the binary tree of probabilities probs, whose length
// is the number of values, a power of two.
func (d *RangeDecoder) Tree(probs []uint16) (uint32, error) {
	if len(probs) < 2 {
		return 0, d.check()
	}
	var v uint32
	d.r, v = decodeTree(d.r, d.in, probs)
	return v, d.check()
}

// ReverseTree decodes n bits, low first, in a binary tree of probabilities, as
// RangeEncoder.ReverseTree codes them. It fails, decoding nothing, if probs has
// not 1<<n entries or n is over 32.
func (d *RangeDecoder) ReverseTree(probs []uint16, n int) (uint32, error) {
	if n > 32 || n > 0 && uint64(len(probs)) < 1<<n {
		return 0, fmt.Errorf("lzmacore: a tree of %d bits in %d probabilities", n, len(probs))
	}
	var v uint32
	d.r, v = decodeReverse(d.r, d.in, probs, uint32(max(n, 0)))
	return v, d.check()
}

// Finished reports whether the coder is where a stream may end.
func (d *RangeDecoder) Finished() bool { return d.r.code == 0 }

// Offset is the number of bytes of the data used.
func (d *RangeDecoder) Offset() int { return min(d.r.ip, len(d.in)) }
