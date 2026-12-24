package lz4

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/xxhash"
)

var (
	errEarlyNext    = errors.New("lz4: Next before the end of the current frame")
	errInvalidWrite = errors.New("lz4: a writer returned an impossible count")
)

// maxExpansion bounds the output of one block of n bytes: no input byte stands
// for more than 255 bytes of output.
func maxExpansion(n int) int {
	if n > (math.MaxInt-64)/255 {
		return math.MaxInt
	}
	return 255*n + 64
}

// frame is the state of the frame being decoded, shared by Decompress and
// Reader.
type frame struct {
	cfg   *readerConfig
	meter core.Meter
	h     Header
	dict  []byte
	size  int64 // output so far
	sum   xxhash.State32
}

func newFrame(cfg *readerConfig) frame {
	return frame{cfg: cfg, meter: core.NewMeter(cfg.limits, "lz4", "")}
}

// checkSkippable bounds a skippable frame that will be held for the handler.
func (f *frame) checkSkippable(n uint32) error {
	if f.cfg.skippable == nil {
		return nil
	}
	max := core.Resolve(f.cfg.maxSkippable, DefaultMaxSkippableSize)
	if int64(n) > max {
		return &LimitError{Format: "lz4", Limit: "MaxSkippableSize", Max: max, Value: int64(n)}
	}
	if uint64(n) > math.MaxInt {
		return &LimitError{Format: "lz4", Limit: "MaxSkippableSize", Max: math.MaxInt, Value: int64(n)}
	}
	return nil
}

func (f *frame) legacy() error {
	return core.CheckWindow(f.cfg.limits, "lz4", legacyBlockSize, DefaultMaxBlockSize)
}

// start begins a standard frame whose header is b, found at offset at.
func (f *frame) start(b []byte, at int64) error {
	h, err := ParseHeader(b)
	if err != nil {
		var fe *FormatError
		var ce *ChecksumError
		if errors.As(err, &fe) {
			fe.Offset += at
		} else if errors.As(err, &ce) {
			ce.Offset += at
		}
		return err
	}
	if err := core.CheckWindow(f.cfg.limits, "lz4", uint64(h.BlockMaxSize), DefaultMaxBlockSize); err != nil {
		return err
	}
	if h.ContentSize > f.meter.Room() {
		m := core.Resolve(f.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
		return &LimitError{Format: "lz4", Limit: "MaxTotalSize", Max: m, Value: h.ContentSize}
	}
	if f.dict, err = f.cfg.dictionary(&h); err != nil {
		return err
	}
	f.h, f.size = h, 0
	f.sum.Reset(0)
	return nil
}

// room returns how many bytes a block of n input bytes may be given for its
// output.
func (f *frame) room(stored bool, n int) int {
	r := f.h.BlockMaxSize
	if f.h.ContentSize >= 0 {
		r = int(min(int64(r), f.h.ContentSize-f.size))
	}
	r = int(min(int64(r), f.meter.Room()))
	if !stored {
		r = min(r, maxExpansion(n))
	}
	return r
}

// overflow is the error for a block that does not fit in room.
func (f *frame) overflow(room int, at int64) error {
	switch {
	case f.meter.Room() == int64(room):
		// The meter words the error.
		return f.meter.Add(room+1, 0)
	case f.h.ContentSize >= 0 && f.h.ContentSize-f.size == int64(room):
		return formatError(at, "no more output than the declared content size")
	}
	return formatError(at, "a block of at most the frame's block maximum")
}

// block decodes one block into dst[di:di+room], with dst[:di] as history, and
// returns the new end. data starts with the block's content, which is followed
// by its checksum if the frame has them. at is the offset of data in the input
// and consumed that of its end.
func (f *frame) block(dst []byte, di, room int, data []byte, stored bool, at int64) (int, error) {
	consumed := at + int64(len(data))
	if f.h.BlockChecksum {
		n := len(data) - 4
		if !f.cfg.skipChecksum && xxhash.Sum32(data[:n], 0) != binary.LittleEndian.Uint32(data[n:]) {
			return di, checksumError(at+int64(n), "block")
		}
		data = data[:n]
	}
	end := di
	if stored {
		if len(data) > room {
			return di, f.overflow(room, at)
		}
		end += copy(dst[di:], data)
	} else {
		var pos int
		var status blockStatus
		end, pos, status = decodeBlock(dst[:di+room], di, data, f.dict)
		switch status {
		case blockOK:
		case blockOverflow:
			return di, f.overflow(room, at+int64(pos))
		default:
			return di, formatError(at+int64(pos), status.expected())
		}
	}
	if err := f.meter.Add(end-di, consumed); err != nil {
		return di, err
	}
	f.size += int64(end - di)
	if f.h.ContentChecksum && !f.cfg.skipChecksum {
		f.sum.Write(dst[di:end])
	}
	return end, nil
}

// checkSize checks a block size word and returns the size of the content and
// whether it is stored.
func (f *frame) checkSize(word uint32, at int64) (int, bool, error) {
	n := int(word &^ storedBlock)
	if n > f.h.BlockMaxSize {
		return 0, false, formatError(at, "a block size within the frame's block maximum")
	}
	return n, word&storedBlock != 0, nil
}

// finish checks the end of a frame; checksum is the word after the end mark.
func (f *frame) finish(checksum []byte, at int64) error {
	if f.h.ContentSize >= 0 && f.size != f.h.ContentSize {
		return formatError(at, "as much content as the header declares")
	}
	if f.h.ContentChecksum && !f.cfg.skipChecksum && binary.LittleEndian.Uint32(checksum) != f.sum.Sum32() {
		return checksumError(at, "content")
	}
	return nil
}

func (f *frame) legacyBlock(dst []byte, room int, data []byte, at int64) (int, error) {
	end, pos, status := decodeBlock(dst[:room], 0, data, nil)
	switch {
	case status == blockOverflow && f.meter.Room() == int64(room):
		return 0, f.meter.Add(room+1, 0)
	case status != blockOK:
		return 0, formatError(at+int64(pos), status.expected())
	}
	return end, f.meter.Add(end, at+int64(len(data)))
}

func (f *frame) legacyRoom(n int) int {
	return int(min(int64(min(legacyBlockSize, maxExpansion(n))), f.meter.Room()))
}

// Decompress appends the content of every frame in src to dst: standard frames
// and legacy frames, one after another, with skippable frames between them.
// src must end with its last frame, and an empty src is an error. The output is
// limited to 1 GiB unless WithLimits says otherwise. With WithSingleFrame only
// the first frame is read, as a Reader does, and the rest is ignored. Nothing is written to the
// array of dst beyond the result, and dst must not overlap src. On an error dst
// is returned as it was, and its spare capacity may have been written. It is
// safe for concurrent use.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	cfg := newReaderConfig(opts)
	f := newFrame(&cfg)
	out := dst
	pos := 0
	need := func(n uint32) ([]byte, error) {
		if uint64(n) > uint64(len(src)-pos) {
			return nil, truncated(int64(len(src)), "the rest of a frame")
		}
		b := src[pos : pos+int(n)]
		pos += int(n)
		return b, nil
	}
	word := func() (uint32, error) {
		b, err := need(4)
		if err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint32(b), nil
	}
	for first := true; first || pos < len(src); first = false {
		start := pos
		magic, err := word()
		if err != nil {
			return dst, err
		}
		switch {
		case magic&^15 == skippableMagic:
			n, err := word()
			if err != nil {
				return dst, err
			}
			if err := f.checkSkippable(n); err != nil {
				return dst, err
			}
			data, err := need(n)
			if err != nil {
				return dst, err
			}
			if cfg.skippable != nil {
				if err := cfg.skippable(int(magic&15), data); err != nil {
					return dst, err
				}
			}
		case magic == legacyMagic:
			if err := f.legacy(); err != nil {
				return dst, err
			}
			for pos < len(src) {
				at := pos
				n, err := word()
				if err != nil {
					return dst, err
				}
				if isMagic(n) {
					pos = at
					break
				}
				if n == 0 {
					break
				}
				if n > legacyBound {
					return dst, formatError(int64(at), "a legacy block size")
				}
				data, err := need(n)
				if err != nil {
					return dst, err
				}
				room := f.legacyRoom(len(data))
				out = slices.Grow(out, room)
				end, err := f.legacyBlock(out[len(out):len(out)+room], room, data, int64(at+4))
				if err != nil {
					return dst, err
				}
				out = out[:len(out)+end]
				if cfg.single && end < legacyBlockSize {
					break
				}
			}
			if cfg.single {
				return out, nil
			}
		default:
			pos = start
			header := src[pos:min(len(src), pos+maxHeader)]
			if len(header) > 4 {
				header = header[:min(len(header), headerLength(header[4]))]
			}
			if err := f.start(header, int64(start)); err != nil {
				return dst, err
			}
			pos += f.h.Length
			if s := f.h.ContentSize; s > 0 {
				// Reserve the whole frame at once, as far as the input could
				// possibly fill it.
				out = slices.Grow(out, int(min(s, int64(maxExpansion(len(src)-pos)))))
			}
			frameStart := len(out)
			for {
				at := pos
				w, err := word()
				if err != nil {
					return dst, err
				}
				if w == 0 {
					break
				}
				n, stored, err := f.checkSize(w, int64(at))
				if err != nil {
					return dst, err
				}
				total := n
				if f.h.BlockChecksum {
					total += 4
				}
				data, err := need(uint32(total))
				if err != nil {
					return dst, err
				}
				room := f.room(stored, n)
				out = slices.Grow(out, room)
				from := len(out)
				if !f.h.Independent {
					from = frameStart
				}
				di := len(out) - from
				end, err := f.block(out[from:len(out)+room], di, room, data, stored, int64(at+4))
				if err != nil {
					return dst, err
				}
				out = out[:from+end]
			}
			at := pos
			var sum []byte
			if f.h.ContentChecksum {
				if sum, err = need(4); err != nil {
					return dst, err
				}
			}
			if err := f.finish(sum, int64(at)); err != nil {
				return dst, err
			}
			if cfg.single {
				return out, nil
			}
		}
	}
	return out, nil
}

type readerState uint8

const (
	atFrame readerState = iota
	inBlocks
	inLegacy
)

// Reader decompresses the frames of an underlying reader, one after another. It
// is not safe for concurrent use.
type Reader struct {
	r       io.Reader
	cfg     readerConfig
	f       frame
	state   readerState
	peeked  uint32 // a magic number already read after a legacy frame
	hasPeek bool
	frames  int
	paused  bool // at the end of a frame, with WithSingleFrame
	in, out int64
	window  []byte // decoded blocks; window[:hist] may be referred to
	hist    int
	pending []byte // decoded and not yet read
	input   []byte
	scratch [maxHeader]byte
	err     error
	guard   core.Guard
}

// NewReader returns a Reader of the frames in r: standard and legacy frames one
// after another, with skippable frames between them, up to the end of r, or one
// at a time with WithSingleFrame. It reads nothing until the first Read and
// never reads past what it is decoding, except to find the end of a legacy
// frame, which only the next frame or the end of input shows. An r with no frame at all is an error. Output is limited
// to 1 GiB unless WithLimits says otherwise.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{cfg: newReaderConfig(opts)}
	z.Reset(r)
	return z
}

// Reset discards the state of z and reads from r with the same options.
func (z *Reader) Reset(r io.Reader) {
	z.guard.Reopen()
	z.r = r
	z.f = newFrame(&z.cfg)
	z.state, z.hasPeek, z.frames, z.paused = atFrame, false, 0, false
	z.in, z.out, z.hist = 0, 0, 0
	z.pending, z.err = nil, nil
}

// Close releases the Reader's buffers and returns the error that ended
// decoding, if one did: nil at the end of the input, or for a Reader left part
// way through. It does not close the underlying reader. Reading again needs a
// Reset.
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
	z.window, z.input, z.pending = nil, nil, nil
	z.r = nil
	z.err = errClosedReader
	return err
}

var errClosedReader = core.ClosedError("lz4: read from a closed Reader")

// Frames returns the number of frames decoded to their end, skippable ones
// included.
func (z *Reader) Frames() int { return z.frames }

// InputOffset returns the number of compressed bytes decoded so far.
func (z *Reader) InputOffset() int64 { return z.in }

// OutputOffset returns the number of bytes Read has returned.
func (z *Reader) OutputOffset() int64 { return z.out }

// leave ends a call that Enter began.
func (z *Reader) leave() {
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
}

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

// WriteTo implements io.WriterTo, which io.Copy uses: it writes to w what
// Read would return, up to where Read would return io.EOF, straight from the
// Reader's buffer. It returns the number of bytes written, and nil for that
// io.EOF. After an error from w, the bytes w did not take are still to be read.
func (z *Reader) WriteTo(w io.Writer) (int64, error) {
	if err := z.guard.Enter(errClosedReader); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.writeTo(w)
}

func (z *Reader) writeTo(w io.Writer) (int64, error) {
	var total int64
	for {
		if len(z.pending) > 0 {
			n, err := w.Write(z.pending)
			if n < 0 || n > len(z.pending) {
				n, err = 0, errInvalidWrite
			} else if err == nil && n < len(z.pending) {
				err = io.ErrShortWrite
			}
			z.pending = z.pending[n:]
			z.out += int64(n)
			total += int64(n)
			if err != nil {
				return total, err
			}
			continue
		}
		if z.err == io.EOF {
			return total, nil
		}
		if z.err != nil {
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
// it consumes what it reads. It is an error to call it before Read
// has reached the end of a frame.
func (z *Reader) Next() error {
	if err := z.guard.Enter(errClosedReader); err != nil {
		return err
	}
	defer z.leave()
	return z.nextFrame()
}

func (z *Reader) nextFrame() error {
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

func (z *Reader) word() (uint32, error) {
	b := z.scratch[:4]
	if err := z.fill(b, "a 4-byte field"); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

// next reads the word that starts a frame or a legacy block; io.EOF means the
// input ended before it.
func (z *Reader) next() (uint32, error) {
	b := z.scratch[:4]
	n, err := io.ReadFull(z.r, b)
	z.in += int64(n)
	switch err {
	case nil:
		return binary.LittleEndian.Uint32(b), nil
	case io.ErrUnexpectedEOF:
		return 0, truncated(z.in, "a frame magic number")
	}
	return 0, err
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

// reserve makes room for n more bytes in the window after the history.
func (z *Reader) reserve(n int) {
	if z.hist+n <= len(z.window) {
		return
	}
	keep := min(z.hist, windowSize)
	old := z.window
	if keep+n > len(old) {
		// Grow towards the room two whole blocks need, so that the history is
		// moved rarely.
		full := windowSize + 2*z.f.h.BlockMaxSize
		if z.f.h.Independent || z.state == inLegacy {
			full = 0
		}
		z.window = make([]byte, max(keep+n, min(full, 2*len(old))))
	}
	copy(z.window, old[z.hist-keep:z.hist])
	z.hist = keep
}

// step decodes up to the next block of output or the end of a frame.
func (z *Reader) step() error {
	switch z.state {
	case atFrame:
		return z.startFrame()
	case inLegacy:
		return z.legacyStep()
	}
	at := z.in
	w, err := z.word()
	if err != nil {
		return err
	}
	if w == 0 {
		var sum []byte
		at = z.in
		if z.f.h.ContentChecksum {
			sum = z.scratch[:4]
			if err := z.fill(sum, "a content checksum"); err != nil {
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
	n, stored, err := z.f.checkSize(w, at)
	if err != nil {
		return err
	}
	total := n
	if z.f.h.BlockChecksum {
		total += 4
	}
	at = z.in
	data, err := z.content(total)
	if err != nil {
		return err
	}
	room := z.f.room(stored, n)
	if z.f.h.Independent {
		z.hist = 0
	}
	z.reserve(room)
	end, err := z.f.block(z.window[:z.hist+room], z.hist, room, data, stored, at)
	if err != nil {
		return err
	}
	z.pending = z.window[z.hist:end]
	if !z.f.h.Independent {
		z.hist = end
	}
	return nil
}

func (z *Reader) startFrame() error {
	magic, peeked := z.peeked, z.hasPeek
	if peeked {
		z.hasPeek = false
		binary.LittleEndian.PutUint32(z.scratch[:4], magic)
	} else {
		var err error
		if magic, err = z.next(); err != nil {
			if err == io.EOF && z.frames == 0 {
				return truncated(0, "a frame")
			}
			return err
		}
	}
	at := z.in - 4
	switch {
	case magic&^15 == skippableMagic:
		n, err := z.word()
		if err != nil {
			return err
		}
		if err := z.f.checkSkippable(n); err != nil {
			return err
		}
		if z.cfg.skippable == nil {
			copied, err := io.CopyN(io.Discard, z.r, int64(n))
			z.in += copied
			if err == io.EOF {
				return truncated(z.in, "the rest of a skippable frame")
			}
			if err != nil {
				return err
			}
		} else {
			data, err := z.content(int(n))
			if err != nil {
				return err
			}
			if err := z.cfg.skippable(int(magic&15), data); err != nil {
				return err
			}
		}
		z.frames++
		return nil
	case magic == legacyMagic:
		if err := z.f.legacy(); err != nil {
			return err
		}
		z.state, z.hist = inLegacy, 0
		return nil
	case magic != frameMagic:
		return formatError(at, "a frame magic number")
	}
	b := z.scratch[:]
	if err := z.fill(b[4:7], "a frame descriptor"); err != nil {
		return err
	}
	n := headerLength(b[4])
	if b[4]&0xC0 == flagVersion && n > 7 {
		if err := z.fill(b[7:n], "a frame descriptor"); err != nil {
			return err
		}
	} else {
		n = 7
	}
	if err := z.f.start(b[:n], at); err != nil {
		return err
	}
	z.state, z.hist = inBlocks, 0
	return nil
}

func (z *Reader) legacyStep() error {
	at := z.in
	n, err := z.next()
	switch {
	case err == io.EOF:
		z.frames++
		z.state = atFrame
		return io.EOF
	case err != nil:
		return err
	case isMagic(n):
		z.peeked, z.hasPeek = n, true
		fallthrough
	case n == 0:
		z.frames++
		z.state = atFrame
		return z.frameEnd()
	case n > legacyBound:
		return formatError(at, "a legacy block size")
	}
	at = z.in
	data, err := z.content(int(n))
	if err != nil {
		return err
	}
	room := z.f.legacyRoom(len(data))
	z.hist = 0
	z.reserve(room)
	end, err := z.f.legacyBlock(z.window, room, data, at)
	if err != nil {
		return err
	}
	z.pending = z.window[:end]
	// Only the last block of a legacy frame may be short (Frame Format,
	// "Legacy frame"), so one frame at a time need not look further.
	if z.cfg.single && end < legacyBlockSize {
		z.frames++
		z.state = atFrame
		return z.frameEnd()
	}
	return nil
}

// frameEnd stops the Reader behind a frame if it is to read one at a time.
func (z *Reader) frameEnd() error {
	if !z.cfg.single {
		return nil
	}
	z.paused = true
	return io.EOF
}
