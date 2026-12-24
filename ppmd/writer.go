package ppmd

import (
	"io"
	"io/fs"
	"sync"
)

// WriterOption configures a writer or a compression function.
type WriterOption func(*writerConfig)

type writerConfig struct {
	marker    bool
	markerSet bool
}

// WithEndMarker says whether the data ends with an end marker, which lets it be
// decoded without knowing the size of the content. The default is what the
// containers do: no marker for variant H, as in 7z, and a marker for variant I,
// as in zip.
func WithEndMarker(marker bool) WriterOption {
	return func(c *writerConfig) { c.marker, c.markerSet = marker, true }
}

const (
	outputSize = 32 << 10
	chunk      = 4 << 10
)

// encoding is a model and its range coder.
type encoding struct {
	h *encoderH
	i *encoderI
}

// release gives the model memory back. The next start takes it again.
func (e *encoding) release() {
	if e.i != nil {
		e.i.detach()
	}
	if e.h != nil {
		e.h.detach()
	}
}

// start prepares the model for p, appending compressed bytes to out.
func (e *encoding) start(p Params, out []byte) {
	e.release()
	if p.Variant == VariantI {
		if e.i == nil {
			e.i, e.h = &encoderI{}, nil
		}
		e.i.attach(p.Memory)
		e.i.init(p.Order, p.Restore)
		e.i.rc.out = out
		e.i.rc.start()
		return
	}
	if e.h == nil {
		e.h, e.i = &encoderH{}, nil
	}
	e.h.attach(p.Memory)
	e.h.init(p.Order)
	e.h.rc.out = out
	e.h.rc.start()
}

func (e *encoding) write(p []byte) {
	if e.i != nil {
		e.i.encodeAll(p)
	} else {
		e.h.encodeAll(p)
	}
}

func (e *encoding) finish(marker bool) {
	if e.i != nil {
		if marker {
			e.i.encodeSymbol(symEnd)
		}
		e.i.rc.flush()
		return
	}
	if marker {
		e.h.encodeSymbol(symEnd)
	}
	e.h.rc.flush()
}

// out is where the compressed bytes not yet handed on are.
func (e *encoding) out() *[]byte {
	if e.i != nil {
		return &e.i.rc.out
	}
	return &e.h.rc.out
}

// Writer compresses what is written to it with PPMd. Close ends the data and
// must be called. It is not safe for concurrent use.
//
// The compressed bytes depend only on the content, the parameters and the
// options, not on how the content is cut into writes.
//
// The zero Writer can be used after ResetParams.
type Writer struct {
	config  writerConfig
	params  Params
	w       io.Writer
	enc     encoding
	buf     []byte
	started bool
	open    bool
	err     error
}

// NewWriter returns a Writer of data compressed with p to w. It fails if p is
// out of range. The model memory is allocated at the first Write.
func NewWriter(w io.Writer, p Params, opts ...WriterOption) (*Writer, error) {
	z := &Writer{}
	for _, o := range opts {
		o(&z.config)
	}
	if err := z.ResetParams(w, p); err != nil {
		return nil, err
	}
	return z, nil
}

// ResetParams starts new data on w with new parameters, keeping the options
// and, where it can, the model memory.
func (z *Writer) ResetParams(w io.Writer, p Params) error {
	p, err := p.resolve()
	if err != nil {
		return err
	}
	z.params = p
	z.Reset(w)
	return nil
}

// Reset starts new data on w with the same parameters and options.
func (z *Writer) Reset(w io.Writer) {
	z.w, z.started, z.open, z.err = w, false, true, nil
}

func (z *Writer) start() {
	if !z.started {
		z.started = true
		if z.buf == nil {
			z.buf = make([]byte, 0, outputSize+4*chunk)
		}
		z.enc.start(z.params, z.buf[:0])
	}
}

// emit writes the compressed bytes held.
func (z *Writer) emit() {
	out := z.enc.out()
	if len(*out) == 0 {
		return
	}
	n, err := z.w.Write(*out)
	if err == nil && n < len(*out) {
		err = io.ErrShortWrite
	}
	z.err = err
	*out = (*out)[:0]
}

// Write implements io.Writer. An error of the underlying writer is permanent
// until Reset.
func (z *Writer) Write(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	if z.err != nil {
		return 0, z.err
	}
	z.start()
	for n := 0; n < len(p); {
		end := min(n+chunk, len(p))
		z.enc.write(p[n:end])
		n = end
		if len(*z.enc.out()) >= outputSize {
			if z.emit(); z.err != nil {
				return n, z.err
			}
		}
	}
	return len(p), nil
}

// Flush writes the compressed bytes the Writer holds. PPMd has no flush point:
// this does not make all that was written decodable, which only Close does, and
// it does not change the data.
func (z *Writer) Flush() error {
	if !z.open {
		return fs.ErrClosed
	}
	if z.err == nil && z.started {
		z.emit()
	}
	return z.err
}

// Close ends the data and writes what is left of it. It does not close the
// underlying writer. Closing again returns the same result.
func (z *Writer) Close() error {
	if !z.open {
		return z.err
	}
	if z.err == nil {
		z.start()
		z.enc.finish(z.marker())
		z.emit()
	}
	z.open = false
	z.enc.release()
	z.enc, z.buf = encoding{}, nil
	return z.err
}

func (z *Writer) marker() bool {
	if z.config.markerSet {
		return z.config.marker
	}
	return z.params.Variant == VariantI
}

var encodings = sync.Pool{New: func() any { return new(encoding) }}

// Compress appends to dst the content of src compressed with p, and returns the
// extended slice. The content does not reduce p.Memory, since the decoder needs
// the same value; see Params.ForSize. It fails only if p is out of range. It is
// safe for concurrent use.
func Compress(dst, src []byte, p Params, opts ...WriterOption) ([]byte, error) {
	p, err := p.resolve()
	if err != nil {
		return dst, err
	}
	z := Writer{params: p}
	for _, o := range opts {
		o(&z.config)
	}
	e := encodings.Get().(*encoding)
	defer func() {
		e.release()
		encodings.Put(e)
	}()
	e.start(p, dst)
	e.write(src)
	e.finish(z.marker())
	out := *e.out()
	*e.out() = nil
	return out, nil
}
