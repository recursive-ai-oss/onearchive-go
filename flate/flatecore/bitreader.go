package flatecore

import (
	"errors"
	"io"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

// BitReader reads a stream of bits, the least significant bit of each byte
// first (RFC 1951 3.1.1). The zero BitReader is an empty one; Reset or Feed
// give it data.
type BitReader struct {
	buf    fb.Buffer
	own    []byte // what Feed has copied
	before int64  // bytes no longer in buf.In
}

// NewBitReader returns a reader of data, which it does not copy: data must not
// change while it is read.
func NewBitReader(data []byte) *BitReader {
	r := new(BitReader)
	r.Reset(data)
	return r
}

// Reset discards everything and starts on data, as NewBitReader does.
func (r *BitReader) Reset(data []byte) {
	r.buf = fb.Buffer{In: data, IEnd: len(data)}
	r.before = 0
}

// Feed adds the next piece of the stream behind what has not been read yet. It
// copies piece, so the caller may reuse it.
func (r *BitReader) Feed(piece []byte) {
	rest := r.buf.In[r.buf.IP:r.buf.IEnd]
	r.before += int64(r.buf.IP)
	r.own = append(append(r.own[:0], rest...), piece...)
	r.buf.In, r.buf.IP, r.buf.IEnd = r.own, 0, len(r.own)
}

// Bits reads a value of n bits, n from 0 to 32. If fewer are left it returns
// io.ErrUnexpectedEOF and reads nothing, so the read can be repeated after
// Feed.
func (r *BitReader) Bits(n int) (uint32, error) {
	if n < 0 || n > 32 {
		return 0, errors.New("flatecore: a read of more than 32 bits, or less than none")
	}
	if r.buf.NB < uint32(n) {
		r.buf.Fill()
		if r.buf.NB < uint32(n) {
			return 0, io.ErrUnexpectedEOF
		}
	}
	return r.buf.Take(uint32(n)), nil
}

// Peek returns the next n bits without reading them, n at most 32, and how many
// of them there are: fewer than n only at the end of the data, where the
// missing bits are zero.
func (r *BitReader) Peek(n int) (value uint32, available int) {
	n = max(0, min(n, 32))
	if r.buf.NB < uint32(n) {
		r.buf.Fill()
	}
	return uint32(r.buf.B & (1<<n - 1)), min(n, int(r.buf.NB))
}

// Align skips to the next byte boundary.
func (r *BitReader) Align() { r.buf.Take(r.buf.NB & 7) }

// Read copies whole bytes, as a stored block holds them. The reader must be at
// a byte boundary. At the end of the data it returns io.EOF.
func (r *BitReader) Read(p []byte) (int, error) {
	if r.buf.NB&7 != 0 {
		return 0, errors.New("flatecore: Read between byte boundaries; call Align first")
	}
	n := 0
	for ; n < len(p) && r.buf.NB > 0; n++ {
		p[n] = byte(r.buf.Take(8))
	}
	c := copy(p[n:], r.buf.In[r.buf.IP:r.buf.IEnd])
	r.buf.IP += c
	if n+c == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n + c, nil
}

// Offset is the number of bytes of the stream that reads have touched; a byte
// read in part counts.
func (r *BitReader) Offset() int64 {
	return r.before + int64(r.buf.IP) - int64(r.buf.NB/8)
}

// Decode reads one code of t. The extra bits that may follow are the caller's
// to read with Bits. It reads nothing when it fails: with io.ErrUnexpectedEOF
// when the data ends inside the code, and with an error matching ErrFormat for
// a code that stands for no usable symbol.
func (r *BitReader) Decode(t *Table) (Symbol, error) {
	if r.buf.NB < MaxCodeLength {
		r.buf.Fill()
	}
	s := t.Lookup(uint32(r.buf.B))
	switch {
	case uint32(s.Bits) > r.buf.NB, s.Bits == 0 && r.buf.NB < MaxCodeLength && len(t.entries) > 0:
		return Symbol{}, io.ErrUnexpectedEOF
	case s.Kind == Invalid:
		return Symbol{}, invalid("a code of a usable symbol")
	}
	r.buf.Take(uint32(s.Bits))
	return s, nil
}
