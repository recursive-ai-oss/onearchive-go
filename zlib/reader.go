package zlib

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

// WithDictionary supplies the preset dictionary for streams that ask for one.
// A stream that asks for another, or for one when none was given, fails with a
// DictionaryError; a stream that asks for none ignores it. dict is not copied
// and must not change while in use.
func WithDictionary(dict []byte) ReaderOption {
	return func(c *readerConfig) { c.opt.Dict = dict }
}

// WithoutChecksum stops the Adler-32 from being checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.opt.NoChecksum = true }
}

// WithTrailingData leaves the bytes after a stream alone: a Reader returns
// io.EOF at the end of the stream without reading further. Buffered returns what
// it had already read, and Next decodes another stream that follows.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.opt.Trailing = true }
}

// Reader decompresses from an io.Reader. It reads ahead, and returns what it has
// decoded before waiting for more input. An error is permanent until Reset. It
// is not safe for concurrent use.
//
// By default bytes after the end of the stream are an error.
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
func (z *Reader) Reset(r io.Reader) { z.r.Reset(deflate.Zlib, r) }

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF.
func (z *Reader) Read(p []byte) (int, error) { return z.r.Read(p) }

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (z *Reader) WriteTo(w io.Writer) (int64, error) { return z.r.WriteTo(w) }

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the Reader usable again. It does not close the underlying reader.
func (z *Reader) Close() error { return z.r.Close() }

// Next moves on to the stream after the one at whose end Read returned io.EOF,
// which happens only with WithTrailingData. It returns io.EOF if
// the input has no more.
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
// By default bytes after the end of the stream are an error.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	return deflate.Decompress(deflate.Zlib, dst, src, options(opts))
}
