package zip

import (
	"io"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/deflate"
)

// A codec decodes and encodes one compression method. Adding a method means
// adding an entry to codecs.
type codec struct {
	// open returns a decoder of src. It reads nothing until the first Read.
	open func(src io.Reader, in decodeInfo) decoder
	// append, when set, appends the content of src, which declares size bytes,
	// to dst in one step. It fails rather than produce more than max(size, 1)
	// bytes.
	append func(dst, src []byte, size int64) ([]byte, error)
	// maxRatio bounds how much output a byte of compressed data is believed to
	// stand for when memory is set aside ahead of decoding.
	maxRatio int64

	// The default level and the levels there are.
	defaultLevel, minLevel, maxLevel int
	// flags are the general purpose bits that describe the encoder's output.
	flags uint16
	// newEncoder returns an encoder that a Writer keeps and resets for each of
	// its entries. The level has been checked.
	newEncoder func(level int, cfg *writerConfig) encoder
	// compress, when set, appends src, compressed, to dst. The bytes are those
	// of the encoder. It does not allocate if dst has room for bound(len(src)).
	compress func(dst, src []byte, level int) ([]byte, error)
	bound    func(n int64) int64
}

// decodeInfo is what a decoder is told about its entry.
type decodeInfo struct {
	limits core.Limits
	size   int64  // of the content; -1 if not known
	flags  uint16 // of the entry
	// trailing is set when src goes on past the compressed stream. Without it,
	// bytes after the stream are an error or show in consumed.
	trailing bool
}

// inner is the limits a decoder applies itself. The output and ratio limits are
// applied by the caller, which knows the entry.
func (in decodeInfo) inner() core.Limits {
	return core.Limits{
		MaxEntrySize: core.Unlimited, MaxTotalSize: core.Unlimited, MaxExpansionRatio: core.Unlimited,
		MaxWindowSize: in.limits.MaxWindowSize, MaxMemory: in.limits.MaxMemory,
	}
}

// An encoder compresses one stream after another.
type encoder interface {
	// reset starts a stream on dst. size is the length of the content to come,
	// or -1; whole says that exactly that much follows.
	reset(dst io.Writer, size int64, whole bool) error
	io.WriteCloser
}

// A decoder reads the content of one entry.
type decoder interface {
	io.Reader
	// consumed returns the number of compressed bytes used, or -1 if the
	// decoder cannot tell.
	consumed() int64
	// unused returns the bytes read from the source after the end of the stream.
	unused() []byte
	// release gives the decoder back; it must not be used afterwards.
	release()
}

// codecs holds the methods that can be decoded and encoded. Store is handled
// apart.
var codecs = map[Method]*codec{
	Deflate:   deflateCodec(deflate.Raw, 1032),
	Deflate64: deflateCodec(deflate.Raw64, believedRatio),
	BZip2:     bzip2Codec,
	LZMA:      lzmaCodec,
	Zstd:      zstdCodec,
	XZ:        xzCodec,
	PPMd:      ppmdCodec,
}

// versionNeeded is the "version needed to extract" of a method (APPNOTE
// 4.4.3.2). Methods it does not list get 1.0, and those of 6.3 get that.
func versionNeeded(m Method) uint16 {
	switch m {
	case Deflate:
		return 20
	case Deflate64:
		return 21
	case BZip2:
		return 46
	case LZMA, PPMd:
		return 63
	}
	return 10
}

// deflateCodec is the codec of Deflate or, with its longer matches and wider
// window, of Deflate64.
func deflateCodec(format deflate.Format, maxRatio int64) *codec {
	// Decoders are pooled by their Trailing option. The size and ratio limits
	// are applied by the caller, which knows the entry.
	var pools [2]sync.Pool
	for i := range pools {
		p := &pools[i]
		p.New = func() any {
			z := &inflater{pool: p, format: format}
			*z.r.Options() = deflate.DecodeOptions{
				Limits:   core.Limits{MaxTotalSize: core.Unlimited, MaxExpansionRatio: core.Unlimited},
				Trailing: i == 1,
			}
			return z
		}
	}
	return &codec{
		open: func(src io.Reader, in decodeInfo) decoder {
			p := &pools[0]
			if in.trailing {
				p = &pools[1]
			}
			z := p.Get().(*inflater)
			z.r.Reset(format, src)
			return z
		},
		append: func(dst, src []byte, size int64) ([]byte, error) {
			return deflate.Decompress(format, dst, src, deflate.DecodeOptions{
				Limits: core.Limits{MaxTotalSize: max(size, 1), MaxExpansionRatio: core.Unlimited},
			})
		},
		maxRatio:     maxRatio,
		defaultLevel: deflate.DefaultLevel, minLevel: deflate.NoCompression, maxLevel: deflate.BestCompression,
		newEncoder: func(level int, _ *writerConfig) encoder {
			z := new(deflater)
			_ = z.w.Init(format, nil, level, deflate.EncodeOptions{}) // the level is valid
			return z
		},
		compress: func(dst, src []byte, level int) ([]byte, error) {
			return deflate.Compress(format, dst, src, level, deflate.EncodeOptions{}, nil)
		},
		// As deflate.Bound, without overflow.
		bound: func(n int64) int64 { return n + n/512 + 64 },
	}
}

type inflater struct {
	r      deflate.Reader
	format deflate.Format
	pool   *sync.Pool
}

func (z *inflater) Read(p []byte) (int, error) { return z.r.Read(p) }
func (z *inflater) consumed() int64            { return z.r.InputOffset() }
func (z *inflater) unused() []byte             { return z.r.Buffered() }

func (z *inflater) release() {
	z.r.Reset(z.format, nil)
	z.pool.Put(z)
}

type deflater struct{ w deflate.Writer }

func (z *deflater) reset(dst io.Writer, _ int64, _ bool) error { z.w.Reset(dst); return nil }
func (z *deflater) Write(p []byte) (int, error)                { return z.w.Write(p) }
func (z *deflater) Close() error                               { return z.w.Close() }
