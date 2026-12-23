package brotli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// The qualities of Compress and NewWriter: the higher, the smaller the output
// and the longer it takes. They are numbered as those of the brotli tool.
const (
	MinQuality     = 0
	MaxQuality     = 11
	DefaultQuality = 11
)

// The window bits of a stream: matches reach back at most 1<<bits - 16 bytes,
// which is also what a decoder has to keep.
const (
	MinWindowBits     = 10
	MaxWindowBits     = maxWindowBits
	DefaultWindowBits = 22
)

// Mode tells the encoder what the data is. It changes only how well it
// compresses.
type Mode int

const (
	ModeGeneric Mode = iota // no assumption; the default
	ModeText                // UTF-8 text
	ModeFont                // WOFF 2.0 font data
)

// WriterOption configures compression.
type WriterOption func(*writerConfig)

type writerConfig struct {
	windowBits int
	mode       Mode
	sizeHint   int64
}

// WithWindowBits sets the window, from MinWindowBits to MaxWindowBits. The
// default is DefaultWindowBits. A larger window finds matches farther back and
// costs both sides memory. Any other value is an error from the function taking
// the option.
func WithWindowBits(bits int) WriterOption {
	return func(c *writerConfig) { c.windowBits = bits }
}

// WithMode says what the data is. The default is ModeGeneric.
func WithMode(m Mode) WriterOption {
	return func(c *writerConfig) { c.mode = m }
}

// WithSizeHint says about how many bytes of input a stream will have, so that a
// short one can declare a smaller window and spare its decoder memory. The
// window is never larger than WithWindowBits allows. A wrong hint is not an
// error. Zero or less, the default, means unknown.
func WithSizeHint(n int64) WriterOption {
	return func(c *writerConfig) { c.sizeHint = n }
}

func newWriterConfig(quality int, opts []WriterOption) (writerConfig, error) {
	c := writerConfig{windowBits: DefaultWindowBits}
	if len(opts) > 0 {
		set := c
		for _, o := range opts {
			o(&set)
		}
		c = set
	}
	switch {
	case quality < MinQuality || quality > MaxQuality:
		return c, core.Invalid(fmt.Errorf("brotli: invalid quality %d: want %d to %d", quality, MinQuality, MaxQuality))
	case c.windowBits < MinWindowBits || c.windowBits > MaxWindowBits:
		return c, core.Invalid(fmt.Errorf("brotli: invalid window bits %d: want %d to %d", c.windowBits, MinWindowBits, MaxWindowBits))
	case c.mode < ModeGeneric || c.mode > ModeFont:
		return c, core.Invalid(fmt.Errorf("brotli: invalid mode %d", c.mode))
	}
	return c, nil
}

var encoders [MaxQuality + 1]sync.Pool

func getEncoder(quality int) *encoder {
	if e, ok := encoders[quality].Get().(*encoder); ok {
		return e
	}
	return new(encoder)
}

// CompressBound returns the most bytes Compress appends for n bytes of input.
// Each Flush of a Writer can add a few to that.
func CompressBound(n int) int { return n + 6*(n>>16+1) + 8 }

// Compress appends src, compressed at the quality (MinQuality to MaxQuality),
// to dst and returns the extended slice. The output is that of a Writer with
// the same options given src and closed. It fails only for an invalid quality
// or option, returning dst as it was. dst must not overlap src. It is safe for
// concurrent use.
func Compress(dst, src []byte, quality int, opts ...WriterOption) ([]byte, error) {
	c, err := newWriterConfig(quality, opts)
	if err != nil {
		return dst, err
	}
	e := getEncoder(quality)
	own := e.w.Out
	e.w.Out = nil
	e.reset(&c, quality)
	e.w.Out = dst
	e.header()
	size := 1 << e.params.blockBits
	for start := 0; ; start += size {
		if len(src)-start <= size {
			e.block(src, start, true)
			break
		}
		e.block(src[:start+size], start, false)
	}
	e.w.Align()
	out := e.w.Out
	e.w.Out = own
	encoders[quality].Put(e)
	return out, nil
}

var errClosed = errors.New("brotli: write to a closed Writer")

// Writer compresses what is written to it into one stream. It holds input back
// until it has a block of it, so Flush or Close it when the output is needed.
// How the input is divided among calls does not change the output. An error of
// the underlying writer is permanent until Reset. It is not safe for concurrent
// use.
//
// The zero Writer is not usable; use NewWriter.
type Writer struct {
	w       io.Writer
	cfg     writerConfig
	quality int
	e       *encoder // nil once closed
	buf     []byte   // buf[:start] is history, buf[start:] the next block
	start   int
	synced  bool // nothing has been coded since the last Flush
	closed  bool
	err     error
}

// NewWriter returns a Writer of one stream to w at the quality (MinQuality to
// MaxQuality). Close writes the end of the stream, so it must be called; it
// does not close w. It fails only for an invalid quality or option.
func NewWriter(w io.Writer, quality int, opts ...WriterOption) (*Writer, error) {
	c, err := newWriterConfig(quality, opts)
	if err != nil {
		return nil, err
	}
	z := &Writer{cfg: c, quality: quality}
	z.Reset(w)
	return z, nil
}

// Reset discards the state of z and starts a new stream to w with the same
// quality and options. Call it after Close to write a further stream.
func (z *Writer) Reset(w io.Writer) {
	if z.e == nil {
		z.e = getEncoder(z.quality)
	}
	z.e.reset(&z.cfg, z.quality)
	z.e.header()
	z.w, z.buf, z.start = w, z.buf[:0], 0
	z.synced, z.closed, z.err = false, false, nil
}

func (z *Writer) usable() error {
	if z.err != nil {
		return z.err
	}
	if z.closed {
		return errClosed
	}
	return nil
}

// send writes the whole bytes the encoder has ready.
func (z *Writer) send() error {
	if out := z.e.w.Out; len(out) > 0 {
		z.e.w.Out = out[:0]
		if _, err := z.w.Write(out); err != nil {
			z.err = err
		}
	}
	return z.err
}

func (z *Writer) encode(last bool) {
	if len(z.buf) > z.start {
		z.synced = false
	}
	z.e.block(z.buf, z.start, last)
	z.start = len(z.buf)
}

// makeRoom drops history that no match can reach any more, a good part at a
// time.
func (z *Writer) makeRoom() {
	window := z.e.window
	if n := z.start - window; n > max(window/2, 1<<16) {
		z.e.slide(n)
		z.buf = z.buf[:copy(z.buf, z.buf[n:])]
		z.start -= n
	}
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	if err := z.usable(); err != nil {
		return 0, err
	}
	size := 1 << z.e.params.blockBits
	written := 0
	for len(p) > 0 {
		// A full block is coded only when more follows it, so that the last
		// one can say it is.
		if len(z.buf)-z.start == size {
			z.encode(false)
			if err := z.send(); err != nil {
				return written, err
			}
			z.makeRoom()
		}
		n := min(len(p), size-(len(z.buf)-z.start))
		z.buf = append(slices.Grow(z.buf, n), p[:n]...)
		written += n
		p = p[n:]
	}
	return written, nil
}

// Flush codes the input held back and ends on a byte boundary, so that a
// decoder can produce everything written so far. It does not flush the
// underlying writer. Flushing often makes the output larger. A Flush with
// nothing written since the last one does nothing.
func (z *Writer) Flush() error {
	if err := z.usable(); err != nil {
		return err
	}
	if len(z.buf) > z.start {
		z.encode(false)
		z.makeRoom()
	}
	if !z.synced {
		writeSync(&z.e.w)
		z.synced = true
	}
	return z.send()
}

// Close writes the rest of the stream. It does not close the underlying writer.
// Closing again does nothing.
func (z *Writer) Close() error {
	if z.err != nil || z.closed {
		return z.err
	}
	z.encode(true)
	z.e.w.Align()
	err := z.send()
	z.closed = true
	encoders[z.quality].Put(z.e)
	z.e, z.w = nil, nil
	return err
}

// String returns the name of the value: "generic", "text" or "font",
// or "unknown" for a value that is none of the constants.
func (m Mode) String() string {
	names := [...]string{"generic", "text", "font"}
	if int(m) < len(names) {
		return names[m]
	}
	return "unknown"
}
