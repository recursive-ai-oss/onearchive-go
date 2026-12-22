package zstd

import (
	"io"
	"slices"
)

// Writer compresses what is written to it into one frame. It is not safe for
// concurrent use.
type Writer struct {
	w       io.Writer
	cfg     writerConfig
	level   int
	block   int      // the longest block
	e       *encoder // held from the first byte of a frame to its end
	buf     []byte   // the history, then from pos the content not yet compressed
	pos     int
	out     []byte
	written int64
	closed  bool
	err     error
}

// NewWriter returns a Writer that compresses to w at level: 1 to MaxLevel, 0
// for DefaultLevel, or a negative level down to MinLevel. It writes nothing
// until more than a block of content (128 KiB) has arrived, or at Flush or
// Close. Close ends the frame; a Writer that is closed without a Write produces
// a frame with no content.
//
// The header declares a content size only if WithContentSize gives one. A frame
// closed before its first block is written is still compressed with the window
// and tables that fit its content, as Compress would; a longer one, or one that
// is flushed, uses those the level has for content of any length.
//
// The compressed bytes depend only on the content, the level and the options,
// never on how the content is split between writes. Where Flush is called does
// change them.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	cfg, err := newWriterConfig(level, opts)
	if err != nil {
		return nil, err
	}
	block := maxBlockSize
	if cfg.windowLog >= 10 && cfg.windowLog < 17 {
		block = 1 << cfg.windowLog
	}
	return &Writer{w: w, cfg: cfg, level: level, block: block}, nil
}

// Reset discards the state of z, so that it writes a new frame to w with the
// same level and options. An unfinished frame is left unfinished.
func (z *Writer) Reset(w io.Writer) {
	z.release()
	z.w, z.written, z.closed, z.err = w, 0, false, nil
}

func (z *Writer) release() {
	if z.e != nil {
		putEncoder(z.e)
		z.e = nil
	}
	z.buf, z.pos = z.buf[:0], 0
}

// begin starts the frame and leaves its header in z.out. The content buffered
// so far is all of it if final.
func (z *Writer) begin(final bool) {
	cfg, size := z.cfg, z.cfg.contentSize
	if final && size < 0 && cfg.sizeHint < 0 {
		size, cfg.noContentSize = int64(len(z.buf)), true
	}
	z.e = encoders.Get().(*encoder)
	z.e.begin(cfg, z.level, size)
	if d := cfg.dict; d != nil {
		z.buf = slices.Insert(z.buf, 0, d.content...)
		z.pos = len(d.content)
		z.e.prime(z.buf[:z.pos])
	}
	z.out = z.e.header(z.out[:0], size)
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	if z.closed {
		return 0, errClosedWriter
	}
	if s := z.cfg.contentSize; s >= 0 && int64(len(p)) > s-z.written {
		return 0, ErrContentSize
	}
	n := 0
	for len(p) > 0 {
		// A full block is compressed only when more content shows that it is
		// not the last.
		if len(z.buf)-z.pos == z.block {
			if z.e == nil {
				z.begin(false)
			}
			if err := z.emit(false); err != nil {
				return n, err
			}
		}
		k := min(len(p), z.block-(len(z.buf)-z.pos))
		z.buf = append(z.buf, p[:k]...)
		p = p[k:]
		n += k
		z.written += int64(k)
	}
	return n, nil
}

// emit compresses the buffered content as a block and writes what is ready.
func (z *Writer) emit(last bool) error {
	z.out = z.e.appendBlock(z.out, z.buf, z.pos, last)
	z.pos = len(z.buf)
	if last {
		z.out = z.e.trailer(z.out)
	} else if delta := z.e.slide(z.pos); delta > 0 {
		z.buf = z.buf[:copy(z.buf, z.buf[delta:])]
		z.pos -= delta
	}
	return z.send()
}

func (z *Writer) send() error {
	if len(z.out) == 0 {
		return nil
	}
	n, err := z.w.Write(z.out)
	if err == nil && n < len(z.out) {
		err = io.ErrShortWrite
	}
	z.out = z.out[:0]
	z.err = err
	return err
}

// Flush writes what has been written to z as complete blocks, so that a reader
// can decode all of it. It makes the output a little larger. It does not flush
// the underlying writer.
func (z *Writer) Flush() error {
	if z.err != nil {
		return z.err
	}
	if z.closed {
		return errClosedWriter
	}
	if z.e == nil {
		z.begin(false)
	}
	if len(z.buf) > z.pos {
		return z.emit(false)
	}
	return z.send()
}

// Close ends the frame. It does not close the underlying writer. Closing again
// does nothing; writing again needs a Reset.
func (z *Writer) Close() error {
	if z.err != nil || z.closed {
		return z.err
	}
	if s := z.cfg.contentSize; s >= 0 && z.written != s {
		z.err = ErrContentSize
		z.release()
		return z.err
	}
	if z.e == nil {
		z.begin(true)
	}
	err := z.emit(true)
	z.closed = true
	z.release()
	return err
}
