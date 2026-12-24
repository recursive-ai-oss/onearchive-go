package bzip2

import (
	"errors"
	"io"
	"slices"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

type readerConfig struct {
	limits     Limits
	noChecksum bool
	trailing   bool
	single     bool
}

// ReaderOption configures a Reader or Decompress.
type ReaderOption func(*readerConfig)

// WithLimits sets the limits. A reader applies MaxTotalSize (default 1 GiB,
// over all streams read since NewReader or Reset, or by one Decompress),
// MaxWindowSize (the block size a stream may declare; default 900,000, the
// largest there is) and, only if set, MaxExpansionRatio.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithoutChecksum stops the block and stream CRCs from being checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.noChecksum = true }
}

// WithTrailingData ignores bytes after a stream that do not start another one,
// as the bzip2 tool does. Streams that follow one another are still all read.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.trailing = true }
}

// WithSingleStream makes a Reader return io.EOF at the end of each stream,
// without looking at what follows; Next moves on to the following stream.
// Decompress with it returns the first stream only and ignores the rest.
func WithSingleStream() ReaderOption {
	return func(c *readerConfig) { c.single = true }
}

// Reader decompresses from an io.Reader. It reads ahead, decodes a block at a
// time and returns what it has decoded before waiting for more input. An error
// is permanent until Reset. It is not safe for concurrent use.
//
// Streams that follow one another are read as one. By default bytes after a
// stream that do not start another one are an error.
//
// The zero Reader can be used after Reset.
type Reader struct {
	d     decoder
	err   error
	guard core.Guard
}

var errNotReset = errors.New("bzip2: Read of a Reader that has no source")

// NewReader returns a Reader on r. Nothing is read until the first use.
//
// Output is limited to 1 GiB in all, and reading past that is a LimitError;
// WithLimits changes it, with Unlimited for none.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{}
	for _, o := range opts {
		o(&z.d.cfg)
	}
	z.Reset(r)
	return z
}

// Reset starts over on r, keeping the options and buffers. It does not
// allocate after the first use.
func (z *Reader) Reset(r io.Reader) {
	buf := z.d.br.buf
	if cap(buf) < 1<<15 {
		buf = make([]byte, 0, 1<<15)
	}
	z.d.br = bitReader{r: r, buf: buf[:0]}
	z.d.reset()
	z.err = nil
	z.guard.Reopen()
}

// leave ends a call that Enter began.
func (z *Reader) leave() {
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
}

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF. The bytes of a block are
// returned before its CRC is checked, so only io.EOF vouches for them.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(errClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.read(p)
}

func (z *Reader) read(p []byte) (int, error) {
	switch {
	case z.err != nil:
		return 0, z.err
	case z.d.br.r == nil:
		return 0, errNotReset
	case len(p) == 0:
		return 0, nil
	}
	n, err := z.d.read(p)
	if err != nil && err != io.EOF {
		z.err = err
	}
	return n, err
}

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the Reader usable again. It does not close the underlying reader.
func (z *Reader) Close() error {
	if !z.guard.Close() {
		return nil
	}
	defer z.guard.Released()
	return z.close()
}

func (z *Reader) close() error {
	err := z.err
	z.d = decoder{cfg: z.d.cfg}
	z.err = errClosed
	if err == errClosed {
		err = nil
	}
	return err
}

var errClosed = core.ClosedError("bzip2: use of a closed Reader")

// Next moves on to the stream after the one at whose end Read returned io.EOF,
// which happens only with WithSingleStream. It returns io.EOF if the input has
// no more streams.
func (z *Reader) Next() error {
	if err := z.guard.Enter(errClosed); err != nil {
		return err
	}
	defer z.leave()
	return z.nextStream()
}

func (z *Reader) nextStream() error {
	if z.err != nil {
		return z.err
	}
	if !z.d.paused {
		return io.EOF
	}
	z.d.paused = false
	err := z.d.streamHeader()
	if err != nil && err != io.EOF {
		z.err = err
	}
	return err
}

// InputOffset returns the number of compressed bytes used since Reset.
func (z *Reader) InputOffset() int64 { return z.d.br.offset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method. At the end of a stream
// these are the bytes that follow it.
func (z *Reader) Buffered() []byte {
	br := &z.d.br
	return br.buf[br.pos-int(br.n/8):]
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

// Decompress appends the whole content of src to dst and returns the extended
// slice. It does not allocate for the output if dst has room for it. On error it
// returns dst as it was passed. It is safe for concurrent use.
//
// Streams that follow one another are read as one. By default bytes after a
// stream that do not start another one are an error, and so is an empty src.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	d := decoders.Get().(*decoder)
	defer func() {
		d.br = bitReader{}
		d.cfg = readerConfig{}
		decoders.Put(d)
	}()
	for _, o := range opts {
		o(&d.cfg)
	}
	d.br = bitReader{buf: src}
	d.reset()
	out := dst
	var spare [512]byte
	for {
		if len(out) < cap(out) {
			n, err := d.read(out[len(out):cap(out)])
			out = out[:len(out)+n]
			if err == io.EOF {
				return out, nil
			}
			if err != nil {
				return dst, err
			}
			continue
		}
		// dst is full: see whether there is more before making room.
		n, err := d.read(spare[:])
		if err == io.EOF {
			return append(out, spare[:n]...), nil
		}
		if err != nil {
			return dst, err
		}
		more := 0
		if d.pending() {
			more = d.left + d.repeat
		}
		out = append(slices.Grow(out, n+more), spare[:n]...)
	}
}
