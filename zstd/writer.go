package zstd

import (
	"context"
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

	jobSize int // 0 without jobs
	batch   int // the content compressed at once when there are jobs
	jobbed  bool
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
	z := &Writer{w: w, cfg: cfg, level: level, block: block}
	if z.jobSize = cfg.jobLength(level, cfg.sizing(cfg.contentSize)); z.jobSize != 0 {
		z.batch = z.jobSize * max(1, min(cfg.workerCount(), maxJobSize/z.jobSize))
	}
	return z, nil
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
	z.buf, z.pos, z.jobbed = z.buf[:0], 0, false
}

// begin starts the frame, in jobs or not, and leaves its header in z.out. The
// content buffered so far is all of it if final.
func (z *Writer) begin(jobbed, final bool) {
	cfg, size := z.cfg, z.cfg.contentSize
	if final && size < 0 && cfg.sizeHint < 0 {
		size, cfg.noContentSize = int64(len(z.buf)), true
	}
	z.e = encoders.Get().(*encoder)
	jobSize := 0
	if jobbed {
		jobSize = z.jobSize
	}
	z.jobbed = jobbed
	z.e.begin(cfg, z.level, size, jobSize)
	if d := cfg.dict; d != nil {
		z.buf = slices.Insert(z.buf, 0, d.content...)
		z.pos = len(d.content)
		if !jobbed {
			z.e.prime(z.buf[:z.pos])
		}
	}
	z.out = z.e.header(z.out[:0], size)
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	return z.WriteContext(context.Background(), p)
}

// WriteContext is Write, stopping with the context's error when ctx is done.
// The frame cannot be continued after that: the Writer needs a Reset.
func (z *Writer) WriteContext(ctx context.Context, p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	if z.closed {
		return 0, errClosedWriter
	}
	if s := z.cfg.contentSize; s >= 0 && int64(len(p)) > s-z.written {
		return 0, ErrContentSize
	}
	// What is buffered is compressed only when more content shows that it does
	// not end the frame: a block, or with jobs one job for each worker.
	full := z.block
	if z.jobSize != 0 {
		full = z.batch
	}
	n := 0
	for len(p) > 0 {
		if len(z.buf)-z.pos >= full {
			if z.e == nil {
				z.begin(z.jobSize != 0, false)
			}
			if err := z.emit(ctx, false); err != nil {
				return n, err
			}
		}
		k := min(len(p), full-(len(z.buf)-z.pos))
		z.buf = append(z.buf, p[:k]...)
		p = p[k:]
		n += k
		z.written += int64(k)
	}
	return n, nil
}

// emit compresses the buffered content and writes what is ready. The frame
// ends with it if last.
func (z *Writer) emit(ctx context.Context, last bool) error {
	var err error
	if z.jobbed {
		err = z.emitJobs(ctx, last)
	} else {
		err = z.emitBlocks(ctx, last)
	}
	if err != nil {
		z.err = err
		z.release()
		return err
	}
	if last {
		z.out = z.e.trailer(z.out)
	}
	return z.send()
}

func (z *Writer) emitBlocks(ctx context.Context, last bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(z.pos+z.block, len(z.buf))
		final := last && end == len(z.buf)
		z.out = z.e.appendBlock(z.out, z.buf[:end], z.pos, final)
		z.pos = end
		rest := z.pos < len(z.buf)
		if !final {
			if delta := z.e.slide(z.pos); delta > 0 {
				z.drop(delta)
			}
		}
		if !rest {
			return nil
		}
	}
}

func (z *Writer) emitJobs(ctx context.Context, last bool) error {
	var err error
	if z.out, err = z.e.runJobs(ctx, z.out, z.buf, z.pos, last); err != nil {
		return err
	}
	z.pos = len(z.buf)
	if delta := z.pos - z.e.history(); delta > 0 && !last {
		if z.e.long != nil {
			z.e.long.Slide(delta)
		}
		z.e.dictEnd = max(z.e.dictEnd-delta, 0)
		z.drop(delta)
	}
	return nil
}

// drop discards the first delta bytes of the history.
func (z *Writer) drop(delta int) {
	z.buf = z.buf[:copy(z.buf, z.buf[delta:])]
	z.pos -= delta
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
// the underlying writer. With jobs it ends the job being gathered, and each job
// that follows starts its history anew, so frequent flushes are slow.
func (z *Writer) Flush() error {
	return z.FlushContext(context.Background())
}

// FlushContext is Flush, stopping like WriteContext when ctx is done.
func (z *Writer) FlushContext(ctx context.Context) error {
	if z.err != nil {
		return z.err
	}
	if z.closed {
		return errClosedWriter
	}
	if z.e == nil {
		z.begin(z.jobSize != 0, false)
	}
	if len(z.buf) > z.pos {
		return z.emit(ctx, false)
	}
	return z.send()
}

// Close ends the frame. It does not close the underlying writer. Closing again
// does nothing; writing again needs a Reset.
func (z *Writer) Close() error {
	return z.CloseContext(context.Background())
}

// CloseContext is Close, stopping like WriteContext when ctx is done.
func (z *Writer) CloseContext(ctx context.Context) error {
	if z.err != nil || z.closed {
		return z.err
	}
	if s := z.cfg.contentSize; s >= 0 && z.written != s {
		z.err = ErrContentSize
		z.release()
		return z.err
	}
	if z.e == nil {
		jobbed := z.jobSize != 0 && len(z.buf) > z.jobSize
		z.begin(jobbed, !jobbed && len(z.buf) <= z.block)
	}
	err := z.emit(ctx, true)
	if err != nil {
		return err
	}
	z.closed = true
	z.release()
	return nil
}
