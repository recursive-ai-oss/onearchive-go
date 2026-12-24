package lzx

import (
	"encoding/binary"
	"errors"
	"slices"
	"strconv"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	// MinWindowBits and MaxWindowBits bound the base-2 logarithm of the window
	// size.
	MinWindowBits = 15
	MaxWindowBits = 21
	// FrameSize is the number of bytes every frame but the last decodes to.
	FrameSize = 32768
)

// translationEnd is where call translation stops: frames that start here or
// later are left alone ([MS-PATCH] 2.2.2).
const translationEnd = 1 << 30

// ReaderOption configures a Decoder or Decompress.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits Limits
}

// WithLimits sets the limits. The default is the zero Limits: at most 1 GiB of
// output.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

func configure(windowBits int, opts []ReaderOption) (c readerConfig, err error) {
	if windowBits < MinWindowBits || windowBits > MaxWindowBits {
		return c, core.Invalid(errors.New("lzx: window bits " + strconv.Itoa(windowBits) + " are outside 15 to 21"))
	}
	for _, o := range opts {
		o(&c)
	}
	return c, nil
}

// Decompress decodes the first size bytes of the stream src, whose frames lie end
// to end, appends them to dst and returns the extended slice. Bytes of src after
// the last frame needed are ignored. A windowBits outside MinWindowBits to
// MaxWindowBits and a negative size are errors. On error it returns dst as it was
// passed. It is safe for concurrent use.
func Decompress(dst, src []byte, windowBits, size int, opts ...ReaderOption) ([]byte, error) {
	config, err := configure(windowBits, opts)
	if err != nil {
		return dst, err
	}
	if size < 0 {
		return dst, core.Invalid(errors.New("lzx: negative size"))
	}
	meter, err := limiter(config.limits, windowBits)
	if err != nil {
		return dst, err
	}
	if int64(size) > meter.Room() {
		return dst, meter.Add(size, int64(len(src)))
	}
	s := new(state)
	s.init(windowBits)
	out := slices.Grow(dst, size)[:len(dst)+size]
	body := out[len(dst):]
	for done, used := 0, 0; done < size; {
		n := min(FrameSize, size-done)
		consumed, err := s.frame(src[used:], body[:done+n], done, min(done, s.windowSize))
		if err != nil {
			var f *FormatError
			if errors.As(err, &f) {
				f.Offset += int64(used)
			}
			return dst, err
		}
		done, used = done+n, used+consumed
		if err := meter.Add(n, int64(used)); err != nil {
			return dst, err
		}
	}
	// Matches copy untranslated bytes, so translation waits until the end.
	if s.translate {
		for at := 0; at < size; at += FrameSize {
			UndoCallTranslation(body[at:min(size, at+FrameSize)], int64(at), s.fileSize)
		}
	}
	return out, nil
}

// Decoder decodes one stream a frame at a time, keeping the window, the trees
// and the repeated offsets between calls. It is not safe for concurrent use. The
// zero Decoder is not usable; make one with NewDecoder.
type Decoder struct {
	state   state
	config  readerConfig
	bits    int
	history []byte // decoded bytes, untranslated; history[:n] is filled
	n       int
	in, out int64
	err     error
}

// NewDecoder returns a decoder of a stream with a window of 1<<windowBits bytes,
// at the start of the stream. A windowBits outside MinWindowBits to
// MaxWindowBits is an error, as is a window the limits forbid.
func NewDecoder(windowBits int, opts ...ReaderOption) (*Decoder, error) {
	config, err := configure(windowBits, opts)
	if err != nil {
		return nil, err
	}
	if _, err := limiter(config.limits, windowBits); err != nil {
		return nil, err
	}
	d := &Decoder{config: config, bits: windowBits}
	d.state.init(windowBits)
	return d, nil
}

// Reset returns the decoder to the start of a stream, clearing any error.
func (d *Decoder) Reset() {
	d.state.reset()
	d.n, d.in, d.out, d.err = 0, 0, 0, nil
}

// WindowBits returns the base-2 logarithm of the window size.
func (d *Decoder) WindowBits() int { return d.bits }

// InputOffset returns the number of compressed bytes consumed since the start of
// the stream.
func (d *Decoder) InputOffset() int64 { return d.in }

// OutputOffset returns the number of bytes decoded since the start of the
// stream.
func (d *Decoder) OutputOffset() int64 { return d.out }

// DecodeFrame decodes the next frame, of size bytes, from the front of src and
// appends it to dst. It returns the extended slice and the number of bytes of
// src the frame occupies, which may be fewer than len(src). size is FrameSize,
// or less for the last frame of a stream; a size outside 0 to FrameSize is an
// error that leaves the decoder usable.
//
// On any other error dst is returned as it was passed, and every later call
// returns the same error until Reset.
func (d *Decoder) DecodeFrame(dst, src []byte, size int) ([]byte, int, error) {
	if size < 0 || size > FrameSize {
		return dst, 0, errors.New("lzx: frame size " + strconv.Itoa(size) + " is outside 0 to 32768")
	}
	if d.err != nil {
		return dst, 0, d.err
	}
	meter, err := limiter(d.config.limits, d.bits)
	if err == nil && int64(size) > meter.Room()-d.out {
		err = &LimitError{Format: "lzx", Limit: "MaxTotalSize", Max: meter.Room(), Value: d.out + int64(size)}
	}
	if err != nil {
		d.err = err
		return dst, 0, err
	}
	window := d.state.windowSize
	// The history is as long as the output needs, up to a window and room to
	// go on in before it is slid back: a short stream must not cost the window
	// it declares.
	if full := window + max(window, 4*FrameSize); d.n+size > full {
		d.n = copy(d.history, d.history[d.n-window:d.n])
	} else if d.n+size > len(d.history) {
		grown := make([]byte, min(full, max(2*len(d.history), d.n+size)))
		copy(grown, d.history[:d.n])
		d.history = grown
	}
	start := d.n
	used, err := d.state.frame(src, d.history[:start+size], start, int(min(d.out, int64(window))))
	if err != nil {
		var f *FormatError
		if errors.As(err, &f) {
			f.Offset += d.in
		}
		d.err = err
		return dst, 0, err
	}
	at := d.out
	d.n, d.in, d.out = start+size, d.in+int64(used), d.out+int64(size)
	// The meter holds the whole stream's output, so the ratio is judged over it.
	if err := meter.Add(int(d.out), d.in); err != nil {
		d.err = err
		return dst, 0, err
	}
	dst = append(dst, d.history[start:d.n]...)
	if d.state.translate {
		UndoCallTranslation(dst[len(dst)-size:], at, d.state.fileSize)
	}
	return dst, used, nil
}

// UndoCallTranslation reverses in place the x86 call translation of one decoded
// frame ([MS-PATCH] 2.2.2). frameOffset is the number of bytes of the stream
// before the frame and fileSize the translation size the stream declares. Frames
// of 10 bytes or fewer and frames that start at 1 GiB or later are left alone.
// Decompress and Decoder call it themselves.
func UndoCallTranslation(frame []byte, frameOffset int64, fileSize uint32) {
	if frameOffset < 0 || frameOffset >= translationEnd {
		return
	}
	for i := 0; i < len(frame)-10; i++ {
		if frame[i] != 0xE8 {
			continue
		}
		operand := frame[i+1:][:4]
		value := int64(int32(binary.LittleEndian.Uint32(operand)))
		current := frameOffset + int64(i)
		if value >= -current && value < int64(fileSize) {
			if value >= 0 {
				value -= current
			} else {
				value += int64(fileSize)
			}
			binary.LittleEndian.PutUint32(operand, uint32(value))
		}
		i += 4
	}
}
