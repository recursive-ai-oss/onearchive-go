package lz4

import (
	"encoding/binary"
	"errors"
	"io"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/xxhash"
)

var errClosed = errors.New("lz4: write to a closed Writer")

// frameEncoder writes the parts of one frame into out.
type frameEncoder struct {
	cfg   writerConfig
	level int
	c     *compressor // held from acquire to release
	// shared says that blocks are appended to an array of the caller's that
	// has room beyond its length.
	shared bool
}

func newFrameEncoder(level int, opts []WriterOption) (frameEncoder, error) {
	var f frameEncoder
	if err := checkLevel(level); err != nil {
		return f, err
	}
	f.cfg = newWriterConfig(opts)
	switch f.cfg.blockSize {
	case 64 << 10, 256 << 10, 1 << 20, 4 << 20:
	default:
		return f, core.Invalid(errors.New("lz4: block size must be 64 KiB, 256 KiB, 1 MiB or 4 MiB"))
	}
	if f.cfg.hasContentSize && f.cfg.contentSize < 0 {
		return f, ErrContentSize
	}
	f.level = level
	return f, nil
}

// acquire takes tables from the pool for one frame.
func (f *frameEncoder) acquire() { f.c = getCompressor(f.level) }

// release returns the tables to the pool.
func (f *frameEncoder) release() {
	if f.c != nil {
		putCompressor(f.c)
		f.c = nil
	}
}

// restart prepares the history of a block that does not continue the last.
func (f *frameEncoder) restart() {
	if f.cfg.dict != nil {
		f.c.loadDictionary(f.cfg.dict)
	} else {
		f.c.reset()
	}
}

func (f *frameEncoder) header(out []byte, contentSize int64) []byte {
	out = binary.LittleEndian.AppendUint32(out, frameMagic)
	at := len(out)
	flags := byte(flagVersion)
	if !f.cfg.linked {
		flags |= flagIndependent
	}
	if f.cfg.blockChecksum {
		flags |= flagBlockChecksum
	}
	if !f.cfg.noChecksum {
		flags |= flagContentChecksum
	}
	if contentSize >= 0 {
		flags |= flagContentSize
	}
	id := uint32(0)
	if f.cfg.dict != nil {
		id = f.cfg.dict.id
	}
	if id != 0 {
		flags |= flagDictionary
	}
	code := byte(4)
	for 1<<(8+2*code) < f.cfg.blockSize {
		code++
	}
	out = append(out, flags, code<<4)
	if contentSize >= 0 {
		out = binary.LittleEndian.AppendUint64(out, uint64(contentSize))
	}
	if id != 0 {
		out = binary.LittleEndian.AppendUint32(out, id)
	}
	return append(out, byte(xxhash.Sum32(out[at:], 0)>>8))
}

// block appends the block for win[start:], stored as it is if compressing does
// not make it smaller.
func (f *frameEncoder) block(out, win []byte, start int) []byte {
	data := win[start:]
	at := len(out)
	out = append(out, 0, 0, 0, 0)
	var size uint32
	if f.shared {
		// The attempt can be longer than the data, which is then stored:
		// made aside, it never reaches past the result in the caller's array.
		f.c.spill = f.c.compress(f.c.spill[:0], win, start)
		if size = uint32(len(f.c.spill)); int(size) < len(data) {
			out = append(out, f.c.spill...)
		}
	} else {
		out = f.c.compress(out, win, start)
		size = uint32(len(out) - at - 4)
	}
	if int(size) >= len(data) {
		out = append(out[:at+4], data...)
		size = uint32(len(data)) | storedBlock
	}
	binary.LittleEndian.PutUint32(out[at:], size)
	if f.cfg.blockChecksum {
		out = binary.LittleEndian.AppendUint32(out, xxhash.Sum32(out[at+4:], 0))
	}
	return out
}

// CompressBound returns the most bytes Compress appends for n bytes of input
// with these options. Each Flush of a Writer can add to that.
//
// It returns no error. A block size that compression would refuse counts as
// 64 KiB if it is smaller than that and as given if larger, and a negative n
// goes into the same sum, giving a number that bounds nothing.
func CompressBound(n int, opts ...WriterOption) int {
	cfg := newWriterConfig(opts)
	size := cfg.blockSize
	if size < 64<<10 {
		size = 64 << 10
	}
	blocks := n/size + 1
	// Header, end mark and content checksum; a size word and a checksum for
	// each block, which is stored if it does not shrink.
	return maxHeader + 8 + n + 8*blocks
}

// Compress appends one frame holding src to dst. Blocks of up to 4 MiB are
// independent, a content checksum is added and the content size written unless
// options say otherwise. It fails for an invalid level or option, or when a
// declared content size is not len(src). Nothing is written to the array of dst
// beyond the result. dst must not overlap src. It is safe for concurrent use.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	f, err := newFrameEncoder(level, opts)
	if err != nil {
		return dst, err
	}
	if f.cfg.hasContentSize && f.cfg.contentSize != int64(len(src)) {
		return dst, ErrContentSize
	}
	size := int64(len(src))
	if f.cfg.noContentSize {
		size = -1
	}
	f.acquire()
	defer f.release()
	f.shared = cap(dst) > len(dst)
	out := f.header(dst, size)
	var buf []byte // the dictionary and the history, when there is a dictionary
	dictLen := 0
	if f.cfg.dict != nil {
		dictLen = len(f.cfg.dict.data)
		buf = slices.Grow(buf, dictLen+min(len(src), f.cfg.blockSize))
		buf = append(buf, f.cfg.dict.data...)
	}
	f.restart()
	lo := 0 // start of the window in src
	for pos := 0; pos < len(src); {
		end := pos + min(f.cfg.blockSize, len(src)-pos)
		if pos > 0 && !f.cfg.linked {
			f.restart()
		}
		switch {
		case f.cfg.dict != nil:
			if pos > 0 {
				if f.cfg.linked {
					keep := min(windowSize, len(buf))
					f.c.slide(len(buf) - keep)
					buf = buf[:copy(buf, buf[len(buf)-keep:])]
				} else {
					buf = buf[:dictLen]
				}
			}
			start := len(buf)
			buf = append(buf, src[pos:end]...)
			out = f.block(out, buf, start)
		case f.cfg.linked:
			if next := max(0, pos-windowSize); next > lo {
				f.c.slide(next - lo)
				lo = next
			}
			out = f.block(out, src[lo:end], pos-lo)
		default:
			out = f.block(out, src[pos:end], 0)
		}
		pos = end
	}
	out = binary.LittleEndian.AppendUint32(out, 0)
	if !f.cfg.noChecksum {
		out = binary.LittleEndian.AppendUint32(out, xxhash.Sum32(src, 0))
	}
	return out, nil
}

// Writer compresses what is written to it into one frame. It is not safe for
// concurrent use.
type Writer struct {
	w      io.Writer
	f      frameEncoder
	buf    []byte // buf[:hist] is history, buf[hist:] input not yet in a block
	hist   int
	out    []byte
	sum    xxhash.State32
	input  int64
	closed bool
	err    error
}

// NewWriter returns a Writer of one frame to w at the level: by default
// independent blocks of up to 4 MiB, a content checksum and no content size.
// The header is written with the first block, and Close writes the end of the
// frame, so Close must be called; it does not close w. It fails for an invalid
// level or option.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	f, err := newFrameEncoder(level, opts)
	if err != nil {
		return nil, err
	}
	z := &Writer{f: f}
	z.Reset(w)
	return z, nil
}

// Reset discards the state of z and starts a new frame to w with the same level
// and options. Call it after Close to write a further frame to the same w.
func (z *Writer) Reset(w io.Writer) {
	z.f.release()
	z.w = w
	z.buf, z.hist = z.buf[:0], 0
	if d := z.f.cfg.dict; d != nil {
		z.buf = append(z.buf, d.data...)
		z.hist = len(d.data)
	}
	z.sum.Reset(0)
	z.input, z.closed, z.err = 0, false, nil
}

func (z *Writer) begin() {
	if z.f.c != nil {
		return
	}
	z.f.acquire()
	z.f.restart()
	size := int64(-1)
	if z.f.cfg.hasContentSize {
		size = z.f.cfg.contentSize
	}
	z.out = z.f.header(z.out[:0], size)
}

func (z *Writer) send() error {
	_, err := z.w.Write(z.out)
	z.out = z.out[:0]
	if err != nil {
		z.err = err
	}
	return err
}

// emit writes one block: win[start:], with win[:start] as history.
func (z *Writer) emit(win []byte, start int) error {
	z.out = z.f.block(z.out, win, start)
	return z.send()
}

// emitBuffered writes the buffered input as a block and keeps what the next
// block may refer to.
func (z *Writer) emitBuffered() error {
	z.begin()
	if len(z.buf) == z.hist {
		return nil
	}
	err := z.emit(z.buf, z.hist)
	if z.f.cfg.linked {
		keep := min(windowSize, len(z.buf))
		z.f.c.slide(len(z.buf) - keep)
		z.buf = z.buf[:copy(z.buf, z.buf[len(z.buf)-keep:])]
		z.hist = keep
	} else {
		z.buf = z.buf[:z.hist]
		z.f.restart()
	}
	return err
}

// Write implements io.Writer. Input is compressed and written to the underlying
// writer a block at a time.
func (z *Writer) Write(p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	if z.closed {
		return 0, errClosed
	}
	if z.f.cfg.hasContentSize && int64(len(p)) > z.f.cfg.contentSize-z.input {
		z.err = ErrContentSize
		return 0, z.err
	}
	written := 0
	size := z.f.cfg.blockSize
	for len(p) > 0 {
		pending := len(z.buf) - z.hist
		var n int
		var err error
		if pending == 0 && len(p) >= size && !z.f.cfg.linked && z.f.cfg.dict == nil {
			// A whole block needs no copy.
			n = size
			z.begin()
			z.account(p[:n])
			err = z.emit(p[:n], 0)
			z.f.restart()
		} else {
			n = min(len(p), size-pending)
			z.account(p[:n])
			z.buf = append(z.buf, p[:n]...)
			if pending+n == size {
				err = z.emitBuffered()
			}
		}
		if err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (z *Writer) account(p []byte) {
	z.input += int64(len(p))
	if !z.f.cfg.noChecksum {
		z.sum.Write(p)
	}
}

// Flush ends the current block and writes it, so that a reader can decode
// everything written so far. It does not flush the underlying writer. Flushing
// often makes the output larger.
func (z *Writer) Flush() error {
	if z.err != nil {
		return z.err
	}
	if z.closed {
		return nil
	}
	if err := z.emitBuffered(); err != nil {
		return err
	}
	// Only the header may be waiting.
	if len(z.out) > 0 {
		return z.send()
	}
	return nil
}

// Close writes the rest of the frame. It does not close the underlying writer.
// Closing again does nothing.
func (z *Writer) Close() error {
	if z.err != nil || z.closed {
		return z.err
	}
	if z.f.cfg.hasContentSize && z.input != z.f.cfg.contentSize {
		z.err = ErrContentSize
		return z.err
	}
	if err := z.emitBuffered(); err != nil {
		return err
	}
	z.out = binary.LittleEndian.AppendUint32(z.out, 0)
	if !z.f.cfg.noChecksum {
		z.out = binary.LittleEndian.AppendUint32(z.out, z.sum.Sum32())
	}
	if err := z.send(); err != nil {
		return err
	}
	z.closed = true
	z.f.release()
	return nil
}
