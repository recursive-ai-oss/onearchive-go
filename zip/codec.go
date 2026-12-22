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
	// open returns a decoder of src that fails on bytes after the compressed
	// stream, unless trailing is set.
	open func(src io.Reader, trailing bool) decoder
	// append appends the content of src, which declares size bytes, to dst. It
	// fails rather than produce more than max(size, 1) bytes.
	append func(dst, src []byte, size int64) ([]byte, error)
	// maxRatio is the most output a byte of compressed data can stand for.
	maxRatio int64

	// The default level and the levels there are.
	defaultLevel, minLevel, maxLevel int
	// newEncoder returns an encoder that a Writer keeps and resets for each of
	// its entries. The level has been checked.
	newEncoder func(level int) encoder
	// compress appends src, compressed, to dst. The bytes are those of the
	// encoder. It does not allocate if dst has room for bound(len(src)).
	compress func(dst, src []byte, level int) ([]byte, error)
	bound    func(n int64) int64
}

// An encoder compresses one stream after another.
type encoder interface {
	reset(dst io.Writer)
	io.WriteCloser
}

// A decoder reads the content of one entry.
type decoder interface {
	io.Reader
	// consumed returns the number of compressed bytes used.
	consumed() int64
	// unused returns the bytes read from the source after the end of the stream.
	unused() []byte
	// release gives the decoder back; it must not be used afterwards.
	release()
}

// codecs holds the methods that can be decoded and encoded. Store is handled
// apart.
var codecs = map[Method]*codec{
	Deflate: {
		open: openDeflate, append: appendDeflate, maxRatio: 1032,
		defaultLevel: deflate.DefaultLevel, minLevel: deflate.NoCompression, maxLevel: deflate.BestCompression,
		newEncoder: newDeflater, compress: compressDeflate,
		// As deflate.Bound, without overflow.
		bound: func(n int64) int64 { return n + n/512 + 64 },
	},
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
	case AES:
		return 51
	case LZMA, PPMd:
		return 63
	}
	return 10
}

type inflater struct {
	r    deflate.Reader
	pool *sync.Pool
}

var inflaters, trailingInflaters = inflaterPool(false), inflaterPool(true)

// inflaterPool keeps decoders by their Trailing option. The size and ratio
// limits are applied by the caller, which knows the entry.
func inflaterPool(trailing bool) *sync.Pool {
	p := new(sync.Pool)
	p.New = func() any {
		z := &inflater{pool: p}
		*z.r.Options() = deflate.DecodeOptions{
			Limits:   core.Limits{MaxTotalSize: core.Unlimited, MaxExpansionRatio: core.Unlimited},
			Trailing: trailing,
		}
		return z
	}
	return p
}

func openDeflate(src io.Reader, trailing bool) decoder {
	p := inflaters
	if trailing {
		p = trailingInflaters
	}
	z := p.Get().(*inflater)
	z.r.Reset(deflate.Raw, src)
	return z
}

func (z *inflater) Read(p []byte) (int, error) { return z.r.Read(p) }
func (z *inflater) consumed() int64            { return z.r.InputOffset() }
func (z *inflater) unused() []byte             { return z.r.Buffered() }

func (z *inflater) release() {
	z.r.Reset(deflate.Raw, nil)
	z.pool.Put(z)
}

func appendDeflate(dst, src []byte, size int64) ([]byte, error) {
	return deflate.Decompress(deflate.Raw, dst, src, deflate.DecodeOptions{
		Limits: core.Limits{MaxTotalSize: max(size, 1), MaxExpansionRatio: core.Unlimited},
	})
}

type deflater struct{ w deflate.Writer }

func newDeflater(level int) encoder {
	z := new(deflater)
	_ = z.w.Init(deflate.Raw, nil, level, deflate.EncodeOptions{}) // the level is valid
	return z
}

func (z *deflater) reset(dst io.Writer)         { z.w.Reset(dst) }
func (z *deflater) Write(p []byte) (int, error) { return z.w.Write(p) }
func (z *deflater) Close() error                { return z.w.Close() }

func compressDeflate(dst, src []byte, level int) ([]byte, error) {
	return deflate.Compress(deflate.Raw, dst, src, level, deflate.EncodeOptions{}, nil)
}
