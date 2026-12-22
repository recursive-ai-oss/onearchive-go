package zip

import (
	"io"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/deflate"
)

// A codec decodes one compression method. Adding a method means adding an entry
// to codecs.
type codec struct {
	// open returns a decoder of src that fails on bytes after the compressed
	// stream, unless trailing is set.
	open func(src io.Reader, trailing bool) decoder
	// append appends the content of src, which declares size bytes, to dst. It
	// fails rather than produce more than max(size, 1) bytes.
	append func(dst, src []byte, size int64) ([]byte, error)
	// maxRatio is the most output a byte of compressed data can stand for.
	maxRatio int64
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

// codecs holds the methods that can be decoded. Store is handled apart.
var codecs = map[Method]*codec{
	Deflate: {open: openDeflate, append: appendDeflate, maxRatio: 1032},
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
