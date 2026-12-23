package zstd

import (
	"encoding/binary"
	"math"
	"slices"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/xxhash"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

var blockDecoders = sync.Pool{New: func() any { return new(zstdcore.BlockDecoder) }}

func getBlockDecoder() *zstdcore.BlockDecoder { return blockDecoders.Get().(*zstdcore.BlockDecoder) }

func putBlockDecoder(d *zstdcore.BlockDecoder) {
	// Drop the references to dictionaries, which the pool must not keep alive.
	d.Reset(0, nil, nil)
	blockDecoders.Put(d)
}

// frame is the state of the frame being decoded, shared by Decompress and
// Reader.
type frame struct {
	cfg   *readerConfig
	meter core.Meter
	sum   xxhash.State64
	h     Header
	dec   *zstdcore.BlockDecoder
	size  int64 // content decoded so far
}

func newFrame(cfg *readerConfig) frame {
	return frame{cfg: cfg, meter: core.NewMeter(cfg.limits, "zstd", "")}
}

// start checks the header of a Zstandard frame at input offset at against the
// limits and prepares to decode its blocks.
func (f *frame) start(h Header, at int64) error {
	if err := core.CheckWindow(f.cfg.limits, "zstd", h.WindowSize, DefaultMaxWindowSize); err != nil {
		return err
	}
	// Three windows and more must be addressable.
	if h.WindowSize > math.MaxInt/4 {
		return &LimitError{Format: "zstd", Limit: "MaxWindowSize", Max: math.MaxInt / 4, Value: core.Clamp(h.WindowSize)}
	}
	if room := f.meter.Room(); h.ContentSize > room {
		max := core.Resolve(f.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
		return &LimitError{Format: "zstd", Limit: "MaxTotalSize", Max: max, Value: core.Clamp(uint64(max-room) + uint64(h.ContentSize))}
	}
	dict, err := f.cfg.dictionary(h.DictionaryID)
	if err != nil {
		return err
	}
	f.h, f.size = h, 0
	if f.dec == nil {
		f.dec = getBlockDecoder()
	}
	f.dec.Reset(h.WindowSize, dict.entropy(), dict.decodingContent())
	if h.Checksum && !f.cfg.skipChecksum {
		f.sum.Reset(0)
	}
	return nil
}

func (f *frame) release() {
	if f.dec != nil {
		putBlockDecoder(f.dec)
		f.dec = nil
	}
}

// blockHeader is the three bytes that start a block (RFC 8878 3.1.1.2).
type blockHeader struct {
	last       bool
	kind, size int
}

// block reads a block header at input offset at.
func (f *frame) block(b []byte, at int64) (blockHeader, error) {
	v := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
	h := blockHeader{last: v&1 != 0, kind: int(v >> 1 & 3), size: int(v >> 3)}
	if h.kind > blockCompressed {
		return h, formatError(at, "a block type other than the reserved one")
	}
	if h.size > f.dec.BlockSize() {
		return h, formatError(at, "a block no larger than the window and 128 KiB")
	}
	return h, nil
}

// content is the number of bytes of input that follow a block header.
func (h blockHeader) content() int {
	if h.kind == blockRLE {
		return 1
	}
	return h.size
}

// room is the most content the next block may produce.
func (f *frame) room() int {
	n := f.dec.BlockSize()
	if f.h.ContentSize >= 0 {
		n = int(min(int64(n), f.h.ContentSize-f.size))
	}
	return n
}

// decode decodes one block, whose content starts at input offset at, into
// out[op:] and returns the new op. out must be at least op+f.room()+slack long,
// and the history of the frame starts at out[base].
func (f *frame) decode(h blockHeader, content, out []byte, base, op int, at int64) (int, error) {
	limit := op + f.room()
	end := op
	switch {
	case h.kind == blockCompressed:
		var err error
		if end, err = f.dec.Decode(content, out, base, op, limit); err != nil {
			return op, shift(err, at)
		}
	case h.size > limit-op:
		return op, formatError(at, "no more content than the header declares")
	case h.kind == blockRLE:
		end += h.size
		fill(out[op:end], content[0])
	default:
		end += copy(out[op:], content)
	}
	return end, f.produced(out[op:end], at+int64(len(content)))
}

// produced accounts for content, checking the limits before it is delivered.
func (f *frame) produced(b []byte, consumed int64) error {
	if err := f.meter.Add(len(b), consumed); err != nil {
		return err
	}
	f.size += int64(len(b))
	if f.h.Checksum && !f.cfg.skipChecksum {
		f.sum.Write(b)
	}
	return nil
}

// finish checks the end of a frame; checksum holds the four bytes after the
// last block if the frame has a checksum, and at is their offset.
func (f *frame) finish(checksum []byte, at int64) error {
	if f.h.ContentSize >= 0 && f.size != f.h.ContentSize {
		return formatError(at, "as much content as the header declares")
	}
	if f.h.Checksum && !f.cfg.skipChecksum && binary.LittleEndian.Uint32(checksum) != uint32(f.sum.Sum64()) {
		return &ChecksumError{Format: "zstd", Offset: at, Checksum: "content checksum"}
	}
	return nil
}

// checkSkippable bounds a skippable frame that will be held for the handler.
func (f *frame) checkSkippable(size uint32) error {
	if f.cfg.skippable == nil {
		return nil
	}
	max := core.Resolve(f.cfg.maxSkippable, DefaultMaxSkippableSize)
	if int64(size) > max {
		return &LimitError{Format: "zstd", Limit: "MaxSkippableSize", Max: max, Value: int64(size)}
	}
	return nil
}

// Decompress appends the content of every frame in src to dst, skipping
// skippable frames. src must end with its last frame, and an empty src is an
// error. The output is limited to 1 GiB, and a frame's window to 128 MiB, unless
// WithLimits says otherwise. With WithSingleFrame only the first frame is
// read, and the rest of src is ignored. Spare capacity of dst may be
// overwritten beyond the result, and dst must not overlap src. On an error dst is returned as it
// was. It is safe for concurrent use.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	cfg := newReaderConfig(opts)
	f := newFrame(&cfg)
	defer f.release()
	out, err := f.all(dst, src)
	if err != nil {
		return dst, err
	}
	return out, nil
}

// all decodes every frame of src, appending to out.
func (f *frame) all(out, src []byte) ([]byte, error) {
	pos := 0
	for first := true; first || pos < len(src); first = false {
		h, err := ParseHeader(src[pos:])
		if err != nil {
			return out, shift(err, int64(pos))
		}
		start := pos
		pos += h.Length
		if h.Skippable {
			if err := f.checkSkippable(h.UserDataSize); err != nil {
				return out, err
			}
			if uint64(h.UserDataSize) > uint64(len(src)-pos) {
				return out, truncated(int64(len(src)), "the rest of a skippable frame")
			}
			data := src[pos : pos+int(h.UserDataSize)]
			pos += len(data)
			if f.cfg.skippable != nil {
				if err := f.cfg.skippable(h.Variant, data); err != nil {
					return out, err
				}
			}
			continue
		}
		if err := f.start(h, int64(start)); err != nil {
			return out, err
		}
		frameStart := len(out)
		if h.ContentSize > 0 {
			// Reserve the whole frame at once, unless the input is too short to
			// plausibly fill it.
			plausible := int64(1<<20) + 255*int64(len(src)-pos)
			out = slices.Grow(out, int(min(h.ContentSize, plausible))+slack)
		} else if h.ContentSize < 0 {
			out = slices.Grow(out, f.estimate(src[pos:]))
		}
		for last := false; !last; {
			if len(src)-pos < 3 {
				return out, truncated(int64(len(src)), "a block header")
			}
			b, err := f.block(src[pos:], int64(pos))
			if err != nil {
				return out, err
			}
			pos += 3
			if b.content() > len(src)-pos {
				return out, truncated(int64(len(src)), "the rest of a block")
			}
			content := src[pos : pos+b.content()]
			if need := f.room() + slack; need > cap(out)-len(out) {
				// At least double, so that little is copied again.
				out = slices.Grow(out, max(need, len(out)-frameStart))
			}
			end, err := f.decode(b, content, out[:cap(out)], frameStart, len(out), int64(pos))
			if err != nil {
				return out, err
			}
			out = out[:end]
			pos += len(content)
			last = b.last
		}
		var sum []byte
		at := pos
		if h.Checksum {
			if len(src)-pos < 4 {
				return out, truncated(int64(len(src)), "a content checksum")
			}
			sum = src[pos : pos+4]
			pos += 4
		}
		if err := f.finish(sum, int64(at)); err != nil {
			return out, err
		}
		if f.cfg.single {
			break
		}
	}
	return out, nil
}

// estimate returns the room to reserve for a frame that does not say how much
// it holds, from the headers of the blocks at the start of src: what they can
// hold at most, no more than the output limit leaves or the input makes likely.
func (f *frame) estimate(src []byte) int {
	likely := min(int64(1<<20)+8*int64(len(src)), f.meter.Room(), math.MaxInt/4)
	block := int64(f.dec.BlockSize())
	n := int64(0)
	for len(src) >= 3 && n < likely {
		v := uint32(src[0]) | uint32(src[1])<<8 | uint32(src[2])<<16
		h := blockHeader{last: v&1 != 0, kind: int(v >> 1 & 3), size: int(v >> 3)}
		if h.kind > blockCompressed || int64(h.size) > block || h.content() > len(src)-3 {
			break
		}
		if h.kind == blockCompressed {
			n += block
		} else {
			n += int64(h.size)
		}
		if h.last {
			break
		}
		src = src[3+h.content():]
	}
	return int(min(n, likely)) + slack
}

// fill sets every byte of b to c.
func fill(b []byte, c byte) {
	if len(b) == 0 {
		return
	}
	b[0] = c
	for n := 1; n < len(b); n *= 2 {
		copy(b[n:], b[:n])
	}
}
