package ppmd

import (
	"io"
	"io/fs"
	"slices"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// ReaderOption configures a reader or a decompression function.
type ReaderOption func(*readerConfig)

type readerConfig struct{ limits Limits }

// WithLimits sets the limits. The default is the zero Limits: at most 256 MiB of
// model memory and at most 1 GiB of output.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

const (
	inputSize = 32 << 10
	// step bounds the output decoded between two checks of the limits.
	step = 64 << 10
)

// Reader decompresses PPMd data from an io.Reader. It reads ahead, so bytes
// after the data may be consumed; they are not examined. Input that ends early
// is an error matching ErrFormat and io.ErrUnexpectedEOF. It is not safe for
// concurrent use.
//
// The zero Reader can be used after ResetParams.
type Reader struct {
	config readerConfig
	params Params
	size   int64 // of the content; -1 if the data ends with a marker

	decoding
	input []byte // the read buffer

	meter    core.Meter
	produced int64
	started  bool
	open     bool
	err      error
	guard    core.Guard
}

// NewReader returns a Reader of data compressed with p. size is the length of
// the content, after which the Reader returns io.EOF; -1, or any negative
// value, means it is not known and the data ends with an end marker. It fails
// if p is out of range. Nothing is read or allocated until the first Read,
// which reports p.Memory over the limit.
func NewReader(r io.Reader, p Params, size int64, opts ...ReaderOption) (*Reader, error) {
	z := &Reader{}
	for _, o := range opts {
		o(&z.config)
	}
	if err := z.ResetParams(r, p, size); err != nil {
		return nil, err
	}
	return z, nil
}

// ResetParams starts over on r with new parameters and size, keeping the
// options and, where it can, the model memory.
func (z *Reader) ResetParams(r io.Reader, p Params, size int64) error {
	p, err := p.resolve()
	if err != nil {
		return err
	}
	z.params, z.size = p, max(size, -1)
	z.Reset(r)
	return nil
}

// Reset starts over on r with the same parameters, size and options.
func (z *Reader) Reset(r io.Reader) {
	z.guard.Reopen()
	if z.input == nil {
		z.input = make([]byte, inputSize)
	}
	z.in = source{r: r, buf: z.input}
	z.restart()
}

func (z *Reader) restart() {
	z.produced, z.started, z.open, z.err = 0, false, true, nil
}

// start checks the limits and prepares the model.
func (z *Reader) start() error {
	z.started = true
	l := z.config.limits
	if l.MaxExpansionRatio == 0 {
		l.MaxExpansionRatio = Unlimited
	}
	z.meter = core.NewMeter(l, "ppmd", "")
	if z.size > z.meter.Room() {
		return &LimitError{Format: "ppmd", Limit: "MaxTotalSize", Max: z.meter.Room(), Value: z.size}
	}
	if err := core.CheckMemory(l, "ppmd", uint64(z.params.Memory), DefaultMaxMemory); err != nil {
		return err
	}
	if z.size == 0 {
		return nil
	}
	return z.decoding.start(z.params)
}

// decoding is a model, its range decoder and their input.
type decoding struct {
	in source
	h  *decoderH
	i  *decoderI
}

// release gives the model memory back once nothing more will be decoded with
// it. The next start takes it again.
func (z *decoding) release() {
	if z.i != nil {
		z.i.detach()
	}
	if z.h != nil {
		z.h.detach()
	}
}

// start prepares the model for p and reads the start of the stream.
func (z *decoding) start(p Params) error {
	z.release()
	if p.Variant == VariantI {
		if z.i == nil {
			z.i, z.h = &decoderI{}, nil
		}
		d := z.i
		d.attach(p.Memory)
		d.init(p.Order, p.Restore)
		d.rc = rangeDecI{in: &z.in}
		d.rc.start()
	} else {
		if z.h == nil {
			z.h, z.i = &decoderH{}, nil
		}
		d := z.h
		d.attach(p.Memory)
		d.init(p.Order)
		d.rc = rangeDecH{in: &z.in}
		if !d.rc.start() && !z.in.overrun {
			return &FormatError{Format: "ppmd", Offset: 0, Expected: "the start of a range coded stream"}
		}
	}
	if z.in.overrun {
		return z.in.short()
	}
	return nil
}

// short is the error for input that ended before the data did.
func (s *source) short() error {
	if s.err != nil && s.err != io.EOF {
		return s.err
	}
	return &FormatError{Format: "ppmd", Offset: s.offset(), Expected: "more compressed data", Err: io.ErrUnexpectedEOF}
}

func (s *source) damage() error {
	return &FormatError{Format: "ppmd", Offset: s.offset(), Expected: "a symbol the model can decode"}
}

// decode fills dst, which is not empty, as far as one step goes. It returns
// io.EOF at the end of the content.
func (z *Reader) decode(dst []byte) (int, error) {
	if !z.started {
		if err := z.start(); err != nil {
			z.release()
			return 0, err
		}
	}
	if z.size >= 0 {
		left := z.size - z.produced
		if left == 0 {
			return 0, io.EOF
		}
		dst = dst[:min(int64(len(dst)), left)]
	}
	// At the output limit one more symbol is decoded: an end marker is fine.
	room := z.meter.Room()
	var over [1]byte
	if room == 0 {
		dst = over[:]
	} else {
		dst = dst[:min(int64(len(dst)), room, step)]
	}
	var n, status int
	if z.i != nil {
		n, status = z.i.decodeInto(dst)
	} else {
		n, status = z.h.decodeInto(dst)
	}
	if err := z.meter.Add(n, z.in.offset()); err != nil {
		z.release()
		return 0, err
	}
	z.produced += int64(n)
	// Nothing more is decoded after an end, an error or the last byte.
	if status != 0 || z.produced == z.size {
		z.release()
	}
	switch status {
	case symShort:
		return n, z.in.short()
	case symDamage:
		return n, z.in.damage()
	case symEnd:
		if z.size >= 0 {
			return n, &FormatError{Format: "ppmd", Offset: z.in.offset(), Expected: "more content before the end marker"}
		}
		return n, io.EOF
	}
	return n, nil
}

// Read implements io.Reader. An error is permanent until Reset.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	n, err := z.read(p)
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
	return n, err
}

func (z *Reader) read(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	if z.err != nil {
		return 0, z.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	var n int
	n, z.err = z.decode(p)
	if n > 0 {
		return n, nil
	}
	return 0, z.err
}

// Close reports the decoding error met, if any, and releases the model memory;
// Reset makes the reader usable again. It does not close the underlying reader.
//
// Close may be called while a Read is running. It then returns nil without
// waiting, and the memory is released when the Read returns, which may still
// give data or an error.
//
// A second Close is harmless: it returns nil, or the decoding error again. A
// Read after Close returns an error matching fs.ErrClosed, until Reset.
func (z *Reader) Close() error {
	if !z.guard.Close() {
		return nil
	}
	defer z.guard.Released()
	return z.close()
}

func (z *Reader) close() error {
	err := z.err
	z.release()
	z.in, z.input, z.h, z.i, z.open = source{}, nil, nil, nil, false
	if err == io.EOF {
		return nil
	}
	return err
}

var readers = sync.Pool{New: func() any { return new(Reader) }}

// Decompress appends to dst the content of src, compressed with p, and returns
// the extended slice. size is as for NewReader; bytes of src after the data are
// ignored. It does not allocate for the output if dst has room for it. On error
// it returns dst as it was passed. It is safe for concurrent use.
func Decompress(dst, src []byte, p Params, size int64, opts ...ReaderOption) ([]byte, error) {
	p, err := p.resolve()
	if err != nil {
		return dst, err
	}
	z := readers.Get().(*Reader)
	defer func() {
		z.release()
		z.in, z.config, z.err = source{}, readerConfig{}, nil
		readers.Put(z)
	}()
	for _, o := range opts {
		o(&z.config)
	}
	z.params, z.size = p, max(size, -1)
	z.in = source{buf: src, end: len(src)}
	z.restart()

	out := dst
	if err := z.start(); err != nil {
		return dst, err
	}
	for {
		if len(out) == cap(out) && (z.size < 0 || z.produced < z.size) {
			// A declared size is not trusted with more than the input suggests.
			grow := int64(max(4*len(src), step))
			if z.size >= 0 {
				grow = min(grow, z.size-z.produced)
			}
			out = slices.Grow(out, int(grow))
		}
		free := out[len(out):cap(out)]
		var end [1]byte
		if len(free) == 0 {
			free = end[:] // the size is reached: decode returns io.EOF
		}
		n, err := z.decode(free)
		if n > 0 && err != nil && err != io.EOF {
			return dst, err
		}
		out = append(out, free[:n]...)
		switch {
		case err == io.EOF:
			return out, nil
		case err != nil:
			return dst, err
		}
	}
}
