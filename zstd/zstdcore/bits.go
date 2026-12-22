package zstdcore

import (
	"encoding/binary"
	"errors"
	"io"
	"math/bits"
)

// backReader reads the bitstreams of RFC 8878 section 4, which are written
// forwards and read from their last bit to their first. n counts the unread
// bits; it goes negative when more were taken than the stream holds, which
// reads as zeros.
type backReader struct {
	in []byte
	n  int
}

// init starts reading in. It reports false if in does not end with the marker
// bit that closes a stream.
func (b *backReader) init(in []byte) bool {
	b.in, b.n = in, 0
	if len(in) == 0 || in[len(in)-1] == 0 {
		return false
	}
	b.n = (len(in)-1)*8 + bits.Len8(in[len(in)-1]) - 1
	return true
}

// load returns the unread bits of in with the next one, bit n-1, at the top. At
// least 57 bits are valid, unless the stream ends sooner; what follows its end
// is zero.
func load(in []byte, n int) uint64 {
	// Bit n-1, the next one, is in byte (n-1)/8: load the eight ending there.
	if i := (n+7)>>3 - 8; i >= 0 && i+8 <= len(in) {
		return binary.LittleEndian.Uint64(in[i:]) << (uint(-n) & 7)
	}
	return loadShort(in, n)
}

// loadShort is load for the first bytes of a stream.
func loadShort(in []byte, n int) uint64 {
	if n <= 0 {
		return 0
	}
	var v uint64
	for k := min(len(in), 8) - 1; k >= 0; k-- {
		v = v<<8 | uint64(in[k])
	}
	return v << (uint(64-n) & 63)
}

// read takes the next k bits, at most 57.
func (b *backReader) read(k uint) uint32 {
	v := uint32(load(b.in, b.n) >> (64 - k))
	b.n -= int(k)
	return v
}

var errBits = errors.New("zstdcore: a read of more than 32 bits, or less than none")

// BitReader reads a stream of bits, the least significant bit of each byte
// first, as an FSE table description is written (RFC 8878 4.1.1). The zero
// BitReader is an empty one.
type BitReader struct {
	data []byte
	pos  int // in bits; past the end only after skip
}

// NewBitReader returns a reader of data, which it does not copy.
func NewBitReader(data []byte) *BitReader { return &BitReader{data: data} }

// Reset discards everything and starts on data.
func (r *BitReader) Reset(data []byte) { *r = BitReader{data: data} }

// Peek returns the next n bits without reading them, n at most 32, and how many
// of them there are: fewer than n only at the end of the data, where the
// missing bits are zero.
func (r *BitReader) Peek(n int) (value uint32, available int) {
	n = max(0, min(n, 32))
	var v uint64
	for i, at := 0, r.pos>>3; i < 5 && at+i < len(r.data); i++ {
		v |= uint64(r.data[at+i]) << (8 * i)
	}
	return uint32(v >> (r.pos & 7) & (1<<n - 1)), max(0, min(n, len(r.data)*8-r.pos))
}

// Bits reads a value of n bits, n from 0 to 32. If fewer are left it returns
// io.ErrUnexpectedEOF and reads nothing.
func (r *BitReader) Bits(n int) (uint32, error) {
	if n < 0 || n > 32 {
		return 0, errBits
	}
	v, have := r.Peek(n)
	if have < n {
		return 0, io.ErrUnexpectedEOF
	}
	r.pos += n
	return v, nil
}

// Align skips to the next byte boundary.
func (r *BitReader) Align() { r.pos = (r.pos + 7) &^ 7 }

// BitOffset is the number of bits read.
func (r *BitReader) BitOffset() int64 { return int64(r.pos) }

// Offset is the number of bytes of the stream that reads have touched; a byte
// read in part counts.
func (r *BitReader) Offset() int64 { return int64(r.pos+7) >> 3 }

// ReverseBitReader reads a bitstream that is written forwards and read from its
// end, as Huffman and FSE coded data is (RFC 8878 4.1 and 4.2): the highest set
// bit of the last byte marks where it starts. The zero ReverseBitReader is an
// empty one.
type ReverseBitReader struct {
	br backReader
}

// Reset starts on data, which it does not copy. It returns an error matching
// ErrFormat, and leaves the reader empty, if data does not end with the marker
// bit.
func (r *ReverseBitReader) Reset(data []byte) error {
	if !r.br.init(data) {
		return corrupt(len(data), "a bitstream ending in its marker bit")
	}
	return nil
}

// Bits reads a value of n bits, n from 0 to 32, the first bit read being the
// highest. If fewer are left it returns io.ErrUnexpectedEOF and reads nothing.
func (r *ReverseBitReader) Bits(n int) (uint32, error) {
	if n < 0 || n > 32 {
		return 0, errBits
	}
	if n > r.br.n {
		return 0, io.ErrUnexpectedEOF
	}
	return r.br.read(uint(n)), nil
}

// Remaining returns the number of bits not yet read. A stream is used up when
// it is 0.
func (r *ReverseBitReader) Remaining() int { return r.br.n }
