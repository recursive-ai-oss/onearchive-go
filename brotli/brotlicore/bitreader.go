package brotlicore

import (
	"errors"
	"io"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// BitReader reads a stream of bits, the least significant bit of each byte
// first (RFC 7932 1.5.1). The zero BitReader is an empty one; Reset or Feed
// give it data.
type BitReader struct {
	buf    brotlibits.Buffer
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
	r.buf = brotlibits.Buffer{In: data}
	r.before = 0
}

// Feed adds the next piece of the stream behind what has not been read yet. It
// copies piece, so the caller may reuse it.
func (r *BitReader) Feed(piece []byte) {
	// The whole bytes held back stay in front, so that Read can still take them.
	from := r.buf.Pos()
	held := r.buf.IP - from
	r.before += int64(from)
	r.own = append(append(r.own[:0], r.buf.In[from:]...), piece...)
	r.buf.In, r.buf.IP = r.own, held
}

// Bits reads a value of n bits, n from 0 to 32. If fewer are left it returns
// io.ErrUnexpectedEOF and reads nothing, so the read can be repeated after
// Feed.
func (r *BitReader) Bits(n int) (uint32, error) {
	if n < 0 || n > 32 {
		return 0, errors.New("brotlicore: a read of more than 32 bits, or less than none")
	}
	v := r.buf.Read(uint(n))
	if r.buf.Short {
		r.buf.Short = false
		return 0, io.ErrUnexpectedEOF
	}
	return v, nil
}

// Peek returns the next n bits without reading them, n at most 32, and how many
// of them there are: fewer than n only at the end of the data, where the
// missing bits are zero.
func (r *BitReader) Peek(n int) (value uint32, available int) {
	n = max(0, min(n, 32))
	if r.buf.NB < uint(n) {
		r.buf.Fill()
	}
	return uint32(r.buf.Val & (1<<n - 1)), min(n, int(r.buf.NB))
}

// Align skips to the next byte boundary. The format wants the bits skipped to be
// zero: it reports whether they were.
func (r *BitReader) Align() (zero bool) { return r.buf.Align() }

// Read copies whole bytes, as an uncompressed meta-block holds them. The reader
// must be at a byte boundary. At the end of the data it returns io.EOF.
func (r *BitReader) Read(p []byte) (int, error) {
	if r.buf.NB%8 != 0 {
		return 0, errors.New("brotlicore: Read between byte boundaries; call Align first")
	}
	r.buf.Unload()
	n := copy(p, r.buf.In[r.buf.IP:])
	r.buf.IP += n
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// Offset is the number of bytes of the stream that reads have touched; a byte
// read in part counts.
func (r *BitReader) Offset() int64 { return r.before + int64(r.buf.Pos()) }

// Decode reads one symbol of the code of t. The extra bits that may follow are
// the caller's to read with Bits. It reads nothing when it fails: with
// io.ErrUnexpectedEOF when the data ends inside the code, and with an error
// matching ErrFormat if t holds no code.
func (r *BitReader) Decode(t *Table) (int, error) {
	if len(t.entries) == 0 {
		return 0, invalid("a table that has been built")
	}
	s := r.buf.Symbol(t.entries)
	if r.buf.Short {
		r.buf.Short = false
		return 0, io.ErrUnexpectedEOF
	}
	return s, nil
}
