package brotli

import (
	"io"
	"io/fs"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// ReaderOption configures a Reader or Decompress.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits   Limits
	trailing bool
}

func newReaderConfig(opts []ReaderOption) (c readerConfig) {
	if len(opts) > 0 {
		var set readerConfig
		for _, o := range opts {
			o(&set)
		}
		c = set
	}
	return c
}

// WithLimits sets the limits. In each field 0 means the default and Unlimited
// means no limit. The default is the zero Limits: at most 1 GiB of output and
// the whole window the format allows.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithTrailingData leaves the bytes after a stream alone: a Reader returns
// io.EOF at the end of the stream without reading further, and Buffered returns
// what it had already read.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.trailing = true }
}

func (c *readerConfig) meter() core.Meter {
	l := c.limits
	if l.MaxExpansionRatio == 0 {
		l.MaxExpansionRatio = Unlimited
	}
	return core.NewMeter(l, format, "")
}

// declare refuses n bytes of output that are announced and not yet produced.
func declare(m *core.Meter, n int, consumed int64) error {
	if int64(n) > m.Room() {
		return m.Add(n, consumed)
	}
	return nil
}

const (
	inputSize = 64 << 10 // more than the largest unit the decoder reads at once
	minOutput = 64 << 10
)

// Reader decompresses from an io.Reader. It reads ahead, and returns what it has
// decoded before waiting for more input, so the data before a flush can be read
// as soon as it arrives. An error is permanent until Reset. It is not safe for
// concurrent use.
//
// By default bytes after the end of the stream are an error.
//
// The zero Reader can be used after Reset.
type Reader struct {
	cfg    readerConfig
	d      decoder
	meter  core.Meter
	src    io.Reader
	srcErr error
	input  []byte
	window []byte
	rp     int // window[rp:d.op] is decoded and not yet read
	err    error
	guard  core.Guard
}

// NewReader returns a Reader on r. Nothing is read until the first use.
//
// Output is limited to 1 GiB in all, and reading past that is a LimitError;
// WithLimits changes it, with Unlimited for none.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{cfg: newReaderConfig(opts)}
	z.Reset(r)
	return z
}

// Reset starts over on r, keeping the options and buffers. It does not
// allocate after the first use.
func (z *Reader) Reset(r io.Reader) {
	if z.window == nil {
		z.input = make([]byte, inputSize)
		z.window = make([]byte, minOutput)
	}
	z.d.reset()
	z.d.limits = z.cfg.limits
	z.d.In = z.input[:0]
	z.meter = z.cfg.meter()
	z.src, z.srcErr, z.err, z.rp = r, nil, nil, 0
	z.guard.Reopen()
}

// fill reads more input after what the decoder has not used.
func (z *Reader) fill() {
	d := &z.d
	used := d.Pos()
	n := copy(z.input, d.In[used:])
	d.IP -= used
	d.dropped += int64(used)
	for tries := 0; ; tries++ {
		m, err := z.src.Read(z.input[n:])
		n += m
		if err == nil && m == 0 && tries >= 100 {
			err = io.ErrNoProgress
		}
		if err != nil {
			z.srcErr = err
		}
		if m > 0 || err != nil {
			break
		}
	}
	d.In = z.input[:n]
}

// makeRoom grows the output buffer, or once it holds the window starts again
// at its beginning, over what is beyond reach. Everything has been read.
func (z *Reader) makeRoom() {
	d := &z.d
	if d.op < len(z.window) {
		return
	}
	// The 16 bytes beyond the window are never referred to (RFC 7932 9.1), so a
	// copy may write that far ahead.
	if limit := max(d.window+16, minOutput); len(z.window) < limit {
		w := make([]byte, min(2*len(z.window), limit))
		copy(w, z.window[:d.op])
		z.window = w
		return
	}
	d.op, z.rp = 0, 0
	d.base = -1 << 30
}

// decode produces more output or sets z.err. All earlier output has been read.
func (z *Reader) decode() {
	d := &z.d
	for {
		z.makeRoom()
		d.out = z.window
		from := d.op
		s := d.step(&z.meter)
		if err := z.meter.Add(d.op-from, d.offset()); err != nil {
			z.err, z.rp = err, d.op
			return
		}
		if s == statusError {
			z.err = d.err
			return
		}
		if d.op > from {
			return
		}
		switch s {
		case statusEnd:
			z.err = z.end()
			return
		case statusInput:
			switch z.srcErr {
			case nil:
				z.fill()
			case io.EOF:
				z.err = d.truncated()
				return
			default:
				z.err = z.srcErr
				return
			}
		}
	}
}

// end checks what follows the stream and returns the error to report.
func (z *Reader) end() error {
	if z.cfg.trailing {
		return io.EOF
	}
	if z.d.Pos() == len(z.d.In) && z.srcErr == nil {
		z.fill()
	}
	switch {
	case z.d.Pos() < len(z.d.In):
		return errTrailing(z.d.offset())
	case z.srcErr != nil:
		return z.srcErr
	}
	return io.EOF
}

func errTrailing(offset int64) error {
	return &FormatError{Format: format, Offset: offset, Expected: "the end of the input after the stream"}
}

// leave ends a call that Enter began.
func (z *Reader) leave() {
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
}

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.read(p)
}

func (z *Reader) read(p []byte) (int, error) {
	if z.window == nil {
		return 0, fs.ErrClosed
	}
	for z.rp == z.d.op {
		if z.err != nil {
			return 0, z.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		z.decode()
	}
	n := copy(p, z.window[z.rp:z.d.op])
	z.rp += n
	return n, nil
}

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (z *Reader) WriteTo(w io.Writer) (total int64, err error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.writeTo(w)
}

func (z *Reader) writeTo(w io.Writer) (total int64, err error) {
	if z.window == nil {
		return 0, fs.ErrClosed
	}
	for {
		if z.rp < z.d.op {
			n, err := w.Write(z.window[z.rp:z.d.op])
			total += int64(n)
			z.rp += n
			if err == nil && z.rp < z.d.op {
				err = io.ErrShortWrite
			}
			if err != nil {
				return total, err
			}
		}
		switch z.err {
		case nil:
			z.decode()
		case io.EOF:
			return total, nil
		default:
			return total, z.err
		}
	}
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
	z.window, z.input, z.src = nil, nil, nil
	z.d.In, z.d.out, z.d.arena, z.d.wide = nil, nil, nil, nil
	z.d.IP, z.d.op, z.rp = 0, 0, 0
	if err == io.EOF {
		return nil
	}
	return err
}

// InputOffset returns the number of compressed bytes used since Reset.
func (z *Reader) InputOffset() int64 { return z.d.offset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method.
func (z *Reader) Buffered() []byte {
	if z.window == nil {
		return nil
	}
	return z.d.In[z.d.Pos():]
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

// Decompress appends the whole content of src to dst and returns the extended
// slice. It does not allocate if dst has room for the content. On error it
// returns dst as it was passed. dst must not overlap src. It is safe for
// concurrent use.
//
// By default bytes after the end of the stream are an error.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	cfg := newReaderConfig(opts)
	d := decoders.Get().(*decoder)
	defer func() {
		// Drop every reference to the caller's memory.
		d.In, d.out, d.err = nil, nil, nil
		decoders.Put(d)
	}()
	d.reset()
	d.limits = cfg.limits
	d.In = src
	meter := cfg.meter()
	full := dst[:cap(dst)]
	d.op, d.base = len(dst), len(dst)
	for {
		end := len(full)
		// With a ratio limit, judge it before decoding much further.
		if cfg.limits.MaxExpansionRatio > 0 {
			end = min(end, d.op+1<<20)
		}
		d.out = full[:end]
		from := d.op
		s := d.step(&meter)
		if err := meter.Add(d.op-from, d.offset()); err != nil {
			return dst, err
		}
		switch s {
		case statusEnd:
			if !cfg.trailing && d.Pos() < len(src) {
				return dst, errTrailing(d.offset())
			}
			return full[:d.op], nil
		case statusFull:
			if d.op == len(full) {
				used := d.op - len(dst)
				want := max(2*used, 4096)
				if used == 0 {
					// The first meta-block says its length.
					want = max(want, min(d.mlen+d.copyLen, 4<<20), 4*min(len(src), 4<<20))
				}
				want = int(min(int64(want), meter.Room()))
				grown := make([]byte, len(full)+want)
				copy(grown, full)
				full = grown
			}
		case statusInput:
			return dst, d.truncated()
		default:
			return dst, d.err
		}
	}
}
