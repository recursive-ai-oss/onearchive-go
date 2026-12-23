package bzip2

import (
	"errors"
	"io"
	"strconv"
	"sync"

	"recursiveai.org/go/onearchive/bzip2/bzip2core"
	"recursiveai.org/go/onearchive/internal/core"
)

// The compression levels: the block size in units of 100,000 bytes.
const (
	BestSpeed       = 1
	BestCompression = 9
	DefaultLevel    = 9 // as the bzip2 tool
)

// The bounds of WithMaxCodeLength and its default. The format allows codes of
// up to 20 bits; the bzip2 tool writes at most 17.
const (
	MinCodeLength        = bzip2core.MinCodeLength
	MaxCodeLength        = bzip2core.MaxCodeLength
	DefaultMaxCodeLength = bzip2core.DefaultMaxCodeLength
)

type writerConfig struct{ maxLength int }

// WriterOption configures compression.
type WriterOption func(*writerConfig)

// WithMaxCodeLength sets the longest Huffman code written, MinCodeLength to
// MaxCodeLength; DefaultMaxCodeLength if not given. Shorter codes cost ratio.
func WithMaxCodeLength(bits int) WriterOption {
	return func(c *writerConfig) { c.maxLength = bits }
}

func newWriterConfig(level int, opts []WriterOption) (writerConfig, error) {
	c := writerConfig{maxLength: DefaultMaxCodeLength}
	for _, o := range opts {
		o(&c)
	}
	if level < BestSpeed || level > BestCompression {
		return c, core.Invalid(errors.New("bzip2: invalid compression level " + strconv.Itoa(level)))
	}
	if c.maxLength < MinCodeLength || c.maxLength > MaxCodeLength {
		return c, core.Invalid(errors.New("bzip2: invalid maximum code length " + strconv.Itoa(c.maxLength)))
	}
	return c, nil
}

var encoders = sync.Pool{New: func() any { return new(encoder) }}

var errWriteClosed = errors.New("bzip2: write to a closed Writer")

// Writer compresses to an io.Writer. It collects a block of input, then
// compresses and writes it, so up to one block stays buffered until Close,
// which ends the stream and is required. An error is permanent until Reset. It
// is not safe for concurrent use.
type Writer struct {
	w     io.Writer
	cfg   writerConfig
	level int
	e     *encoder // held while a stream is being written
	err   error
}

// NewWriter returns a Writer on w at a level from BestSpeed to BestCompression.
// Nothing is written before the first block is full or Close.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	cfg, err := newWriterConfig(level, opts)
	if err != nil {
		return nil, err
	}
	return &Writer{w: w, cfg: cfg, level: level}, nil
}

// Reset discards the stream in progress and starts over on w, keeping the
// options.
func (z *Writer) Reset(w io.Writer) {
	z.release()
	z.w, z.err = w, nil
}

func (z *Writer) acquire() {
	if z.e == nil {
		z.e = encoders.Get().(*encoder)
		z.e.start(z.e.w.Bytes()[:0], z.level, z.cfg.maxLength)
	}
}

func (z *Writer) release() {
	if z.e != nil {
		encoders.Put(z.e)
		z.e = nil
	}
}

// drain writes the whole bytes compressed so far.
func (z *Writer) drain() {
	out := z.e.w.Bytes()
	if len(out) == 0 {
		return
	}
	n, err := z.w.Write(out)
	if err == nil && n < len(out) {
		err = io.ErrShortWrite
	}
	z.e.w.Discard(len(out))
	z.err = err
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	z.acquire()
	n := 0
	for n < len(p) {
		took, block := z.e.add(p[n:])
		n += took
		if block {
			if z.drain(); z.err != nil {
				return n, z.err
			}
		}
	}
	return n, nil
}

// Flush writes nothing until a block is full: it only reports the Writer's
// error. A bzip2 block can be decoded only once it is complete, and ending one
// early would change the output. Blocks are written as they fill, and the rest
// by Close.
func (z *Writer) Flush() error {
	return z.err
}

// Close ends the stream. It does not close the underlying writer. A second
// Close does nothing.
func (z *Writer) Close() error {
	if z.err != nil {
		z.release()
		if z.err == errWriteClosed {
			return nil
		}
		return z.err
	}
	z.acquire()
	z.e.finish()
	z.drain()
	z.release()
	if z.err != nil {
		return z.err
	}
	z.err = errWriteClosed
	return nil
}

// Compress appends src, compressed as one stream at a level from BestSpeed to
// BestCompression, to dst and returns the extended slice. On error it returns
// dst as it was passed. It is safe for concurrent use.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	cfg, err := newWriterConfig(level, opts)
	if err != nil {
		return dst, err
	}
	e := encoders.Get().(*encoder)
	own := e.w.Bytes()[:0] // the buffer Writers use; dst takes its place
	e.start(dst, level, cfg.maxLength)
	for len(src) > 0 {
		n, _ := e.add(src)
		src = src[n:]
	}
	e.finish()
	out := e.w.Bytes()
	e.w.Reset(own)
	encoders.Put(e)
	return out, nil
}
