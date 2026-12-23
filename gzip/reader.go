package gzip

import (
	"io"

	"recursiveai.org/go/onearchive/internal/deflate"
)

// ReaderOption configures a Reader or Decompress.
type ReaderOption func(*readerConfig)

type readerConfig struct{ opt deflate.DecodeOptions }

func options(opts []ReaderOption) deflate.DecodeOptions {
	if len(opts) == 0 {
		return deflate.DecodeOptions{}
	}
	var c readerConfig
	for _, o := range opts {
		o(&c)
	}
	return c.opt
}

// WithLimits sets the limits. The default is the zero Limits: at most 1 GiB of
// output.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.opt.Limits = l }
}

// WithoutChecksum stops the CRC-32, length and header CRC from being checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.opt.NoChecksum = true }
}

// WithTrailingData ignores bytes after a member that do not start another one.
// Members that follow one another are still all read. It is not needed for zero
// padding, which is accepted without it; with it, zero bytes are ignored like
// any others: they are not used up, so InputOffset stops at the end of the
// member, and after WithSingleMember, Next does not take them for the end of
// the input.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.opt.Trailing = true }
}

// WithSingleMember makes a Reader return io.EOF at the end of each member,
// without looking at what follows; Next moves on to the following member.
// Decompress with it returns the first member only.
func WithSingleMember() ReaderOption {
	return func(c *readerConfig) { c.opt.SingleMember = true }
}

// WithMaxHeaderField bounds a header's name or comment, in bytes without the
// terminating zero. Zero means the default of 65535, a negative value no limit.
func WithMaxHeaderField(n int) ReaderOption {
	return func(c *readerConfig) { c.opt.MaxHeaderField = n }
}

// Reader decompresses from an io.Reader. It reads ahead, and returns what it has
// decoded before waiting for more input. An error is permanent until Reset. It
// is not safe for concurrent use.
//
// Members that follow one another are read as one stream. After the last one,
// zero bytes up to the end of the input are padding: they are read, in constant
// memory, and counted by InputOffset. By default any other bytes after a member
// that do not start another one are an error, and so is anything but zero after
// padding has begun, another member included.
//
// The zero Reader can be used after Reset.
type Reader struct{ r deflate.Reader }

// NewReader returns a Reader on r. Nothing is read until the first use.
//
// Output is limited to 1 GiB in all, and reading past that is a LimitError;
// WithLimits changes it, with Unlimited for none.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{}
	*z.r.Options() = options(opts)
	z.Reset(r)
	return z
}

// Reset starts over on r, keeping the options and buffers. It does not
// allocate after the first use.
func (z *Reader) Reset(r io.Reader) { z.r.Reset(deflate.Gzip, r) }

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF.
func (z *Reader) Read(p []byte) (int, error) { return z.r.Read(p) }

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (z *Reader) WriteTo(w io.Writer) (int64, error) { return z.r.WriteTo(w) }

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the Reader usable again. It does not close the underlying reader.
func (z *Reader) Close() error { return z.r.Close() }

// Next moves on to the member after the one at whose end Read returned io.EOF,
// which happens only with WithSingleMember. It returns io.EOF if the input has
// no more, or nothing but zero padding; padding with anything else after it is
// an error. See WithTrailingData for the case with that option.
func (z *Reader) Next() error { return z.r.Next() }

// InputOffset returns the number of compressed bytes used since Reset.
func (z *Reader) InputOffset() int64 { return z.r.InputOffset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method.
func (z *Reader) Buffered() []byte { return z.r.Buffered() }

// Decompress appends the whole content of src to dst and returns the extended
// slice. It does not allocate if dst has room for the content. On error it
// returns dst as it was passed. It is safe for concurrent use.
//
// Members that follow one another are read as one stream, and zero padding at
// the end of src is accepted. By default any other bytes after a member that do
// not start another one are an error; see Reader.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	return deflate.Decompress(deflate.Gzip, dst, src, options(opts))
}
