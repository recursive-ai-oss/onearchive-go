package zstd

import (
	"encoding/binary"
	"io"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

type readerState uint8

const (
	atFrame readerState = iota
	inBlocks
)

// Reader decompresses the frames of an underlying reader, one after another. It
// is not safe for concurrent use.
type Reader struct {
	r       io.Reader
	cfg     readerConfig
	f       frame
	state   readerState
	frames  int
	paused  bool // at the end of a frame, with WithSingleFrame
	in, out int64
	window  []byte // the history of the frame and the block being read out
	op      int    // bytes of window in use
	pending []byte // decoded and not yet read
	input   []byte
	scratch [maxHeader]byte
	err     error
	guard   core.Guard
}

// NewReader returns a Reader of the frames in r: Zstandard frames, with
// skippable frames between them, up to the end of r, or one at a time with
// WithSingleFrame. It reads nothing until the first Read and never reads past
// the frame it is decoding. An r with no
// frame at all is an error. Output is limited to 1 GiB, and a frame's window to
// 128 MiB, unless WithLimits says otherwise. The memory held grows with the
// content of a frame, up to about its window.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{cfg: newReaderConfig(opts)}
	z.Reset(r)
	return z
}

// Reset discards the state of z and reads from r with the same options.
func (z *Reader) Reset(r io.Reader) {
	// A block decoder that a Read is still using is not given back.
	if z.guard.Reopen() {
		z.f.release()
	}
	z.r = r
	z.f = newFrame(&z.cfg)
	z.state, z.frames, z.paused = atFrame, 0, false
	z.in, z.out, z.op = 0, 0, 0
	z.pending, z.err = nil, nil
}

// Close releases the Reader's buffers and returns the error that ended
// decoding, if one did: nil at the end of the input, or for a Reader left part
// way through. It does not close the underlying reader. Reading again needs a
// Reset.
//
// Close may be called while a Read or WriteTo is running. It then returns nil
// without waiting, and the buffers are released when that call returns, which
// may still give data or an error.
//
// A second Close does nothing and returns nil, and a Read after Close returns an
// error other than io.EOF, until Reset.
func (z *Reader) Close() error {
	if !z.guard.Close() {
		return nil
	}
	defer z.guard.Released()
	return z.close()
}

func (z *Reader) close() error {
	err := z.err
	if err == io.EOF || err == errClosedReader {
		err = nil
	}
	z.f.release()
	z.window, z.input, z.pending = nil, nil, nil
	z.r = nil
	z.err = errClosedReader
	return err
}

// Frames returns the number of frames decoded to their end, skippable ones
// included.
func (z *Reader) Frames() int { return z.frames }

// InputOffset returns the number of compressed bytes decoded so far.
func (z *Reader) InputOffset() int64 { return z.in }

// OutputOffset returns the number of bytes Read and WriteTo have delivered.
func (z *Reader) OutputOffset() int64 { return z.out }

// Read implements io.Reader. It returns io.EOF only when the input ends after a
// whole frame, or with WithSingleFrame at the end of each frame; input that ends inside one is an error matching
// io.ErrUnexpectedEOF and ErrFormat.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(errClosedReader); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.read(p)
}

// leave ends a Read, WriteTo or Next.
func (z *Reader) leave() {
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
}

func (z *Reader) read(p []byte) (int, error) {
	for len(z.pending) == 0 {
		if z.err != nil {
			return 0, z.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		z.err = z.step()
	}
	n := copy(p, z.pending)
	z.pending = z.pending[n:]
	z.out += int64(n)
	return n, nil
}

// WriteTo implements io.WriterTo: it writes the rest of the content to w
// without a buffer in between.
func (z *Reader) WriteTo(w io.Writer) (int64, error) {
	if err := z.guard.Enter(errClosedReader); err != nil {
		return 0, err
	}
	defer z.leave()
	var total int64
	for {
		// Closed from w or from elsewhere: the rest is not wanted.
		if z.guard.Closed() {
			return total, errClosedReader
		}
		if len(z.pending) > 0 {
			n, err := w.Write(z.pending)
			total += int64(n)
			z.out += int64(n)
			if err == nil && n < len(z.pending) {
				err = io.ErrShortWrite
			}
			z.pending = z.pending[n:]
			if err != nil {
				return total, err
			}
		}
		if z.err != nil {
			if z.err == io.EOF {
				return total, nil
			}
			return total, z.err
		}
		z.err = z.step()
	}
}

// Next moves on to the frame after the one at whose end Read returned io.EOF,
// which happens only with WithSingleFrame. It reads up to the header of that
// frame, through any skippable frames. It returns io.EOF if the input has no
// more frames, and an error matching ErrFormat if what follows is not a frame:
// call it only where another frame or the end of the input is expected, because
// it consumes what it reads. It is an error to call it before Read or WriteTo
// has reached the end of a frame.
func (z *Reader) Next() error {
	if err := z.guard.Enter(errClosedReader); err != nil {
		return err
	}
	defer z.leave()
	if z.err == nil || len(z.pending) > 0 {
		if z.err != nil && z.err != io.EOF {
			return z.err
		}
		return errEarlyNext
	}
	if z.err != io.EOF || !z.paused {
		return z.err
	}
	z.paused, z.err = false, nil
	for z.state == atFrame {
		if err := z.step(); err != nil {
			z.err = err
			return err
		}
	}
	return nil
}

// fill reads exactly len(b) bytes.
func (z *Reader) fill(b []byte, expected string) error {
	n, err := io.ReadFull(z.r, b)
	z.in += int64(n)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return truncated(z.in, expected)
	}
	return err
}

// content reads n bytes into the input buffer. The buffer grows as the bytes
// arrive, so a claimed size costs nothing until the data is there.
func (z *Reader) content(n int) ([]byte, error) {
	const chunk = 1 << 16
	z.input = z.input[:0]
	for len(z.input) < n {
		k := min(n-len(z.input), max(chunk, len(z.input)))
		z.input = slices.Grow(z.input, k)
		b := z.input[len(z.input) : len(z.input)+k]
		if err := z.fill(b, "the rest of a block or frame"); err != nil {
			return nil, err
		}
		z.input = z.input[:len(z.input)+k]
	}
	return z.input, nil
}

// step reads the next frame header or block and may leave content pending.
func (z *Reader) step() error {
	if z.state == atFrame {
		return z.header()
	}
	at := z.in
	if err := z.fill(z.scratch[:3], "a block header"); err != nil {
		return err
	}
	b, err := z.f.block(z.scratch[:3], at)
	if err != nil {
		return err
	}
	at = z.in
	content, err := z.content(b.content())
	if err != nil {
		return err
	}
	z.makeRoom(z.f.room())
	end, err := z.f.decode(b, content, z.window, 0, z.op, at)
	if err != nil {
		return err
	}
	z.pending = z.window[z.op:end]
	z.op = end
	if !b.last {
		return nil
	}
	at = z.in
	var sum []byte
	if z.f.h.Checksum {
		sum = z.scratch[:4]
		if err := z.fill(sum, "a content checksum"); err != nil {
			z.pending = nil
			return err
		}
	}
	if err := z.f.finish(sum, at); err != nil {
		return err
	}
	z.frames++
	z.state = atFrame
	return z.frameEnd()
}

// frameEnd stops the Reader behind a frame if it is to read one at a time.
func (z *Reader) frameEnd() error {
	if !z.cfg.single {
		return nil
	}
	z.paused = true
	return io.EOF
}

// makeRoom makes the window long enough for a block of up to n more bytes,
// keeping as much history as matches may reach.
func (z *Reader) makeRoom(n int) {
	need := z.op + n + slack
	if need <= len(z.window) {
		return
	}
	// The window is a ring: once it is full, decoding goes on at its front and
	// matches reach round into its end. It is two blocks longer than the
	// frame's window, so that no block overwrites what it may still copy.
	window := int(z.f.h.WindowSize)
	most := window + 2*z.f.dec.BlockSize() + 2*slack
	if s := z.f.h.ContentSize; s >= 0 && s+slack < int64(most) {
		most = int(s) + slack
	}
	if need > most && z.op > window {
		z.f.dec.Rewind(z.window[:z.op])
		z.op = 0
		need = n + slack
	}
	if need > len(z.window) {
		grown := make([]byte, max(need, min(2*len(z.window), most)))
		copy(grown, z.window[:z.op])
		z.window = grown
	}
}

// header reads a frame header, and the whole of a skippable frame.
func (z *Reader) header() error {
	start := z.in
	n, err := io.ReadFull(z.r, z.scratch[:4])
	z.in += int64(n)
	if err != nil {
		if err == io.ErrUnexpectedEOF || (err == io.EOF && z.frames == 0) {
			return truncated(z.in, "a frame magic number")
		}
		return err
	}
	// Ask for exactly the bytes the header is known to need.
	have := 4
	more := func(n int) error {
		if err := z.fill(z.scratch[have:n], "a frame header"); err != nil {
			return err
		}
		have = n
		return nil
	}
	switch magic := binary.LittleEndian.Uint32(z.scratch[:4]); {
	case magic&^15 == skippableMagic:
		err = more(8)
	case magic == frameMagic:
		if err = more(5); err == nil && z.scratch[4]&0x08 == 0 {
			err = more(headerLength(z.scratch[4]))
		}
	}
	if err != nil {
		return err
	}
	h, err := ParseHeader(z.scratch[:have])
	if err != nil {
		return shift(err, start)
	}
	if h.Skippable {
		return z.skip(h)
	}
	if err := z.f.start(h, start); err != nil {
		return err
	}
	z.state, z.op = inBlocks, 0
	return nil
}

func (z *Reader) skip(h Header) error {
	if err := z.f.checkSkippable(h.UserDataSize); err != nil {
		return err
	}
	if z.cfg.skippable == nil {
		n, err := io.CopyN(io.Discard, z.r, int64(h.UserDataSize))
		z.in += n
		if err == io.EOF {
			return truncated(z.in, "the rest of a skippable frame")
		}
		if err != nil {
			return err
		}
	} else {
		data, err := z.content(int(h.UserDataSize))
		if err != nil {
			return err
		}
		if err := z.cfg.skippable(h.Variant, data); err != nil {
			return err
		}
	}
	z.frames++
	return nil
}
