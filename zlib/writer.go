package zlib

import (
	"io"

	"recursiveai.org/go/onearchive/internal/deflate"
)

// Compression levels. 0 stores the data, 1 is the fastest, 12 the smallest; 10
// to 12 search much harder than the levels below. Any other value is an error.
const (
	NoCompression   = deflate.NoCompression
	BestSpeed       = deflate.BestSpeed
	DefaultLevel    = deflate.DefaultLevel
	BestCompression = deflate.BestCompression
)

// Strategy restricts what a Writer may use: StandardStrategy (the zero value),
// HuffmanOnly, RunLength or FixedCodes.
type Strategy = deflate.Strategy

// The strategies. Level 0 stores whatever the strategy.
const (
	// StandardStrategy uses everything the level allows.
	StandardStrategy = deflate.DefaultStrategy
	// HuffmanOnly finds no matches: only the symbols are coded.
	HuffmanOnly = deflate.HuffmanOnly
	// RunLength finds only repeats of the previous byte.
	RunLength = deflate.RunLength
	// FixedCodes writes blocks with the fixed Huffman codes, or stored.
	FixedCodes = deflate.FixedCodes
)

// WriterOption configures a Writer or Compress.
type WriterOption func(*writerConfig)

type writerConfig struct {
	opt deflate.EncodeOptions
}

func writerOptions(opts []WriterOption) writerConfig {
	if len(opts) == 0 {
		return writerConfig{}
	}
	var c writerConfig
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithStrategy sets the strategy. The default is StandardStrategy.
func WithStrategy(s Strategy) WriterOption {
	return func(c *writerConfig) { c.opt.Strategy = s }
}

// WithWriterDictionary sets a preset dictionary. The stream names it by its
// Adler-32, and only its last 32 KiB are used as history. A nil dict means none.
// dict is not copied and must not change while in use.
func WithWriterDictionary(dict []byte) WriterOption {
	return func(c *writerConfig) { c.opt.Dict = dict }
}

// Writer compresses to an io.Writer, one stream from NewWriter or Reset to
// Close. It buffers up to 128 KiB of input
// (512 KiB at levels 10 to 12), and the same bytes come out however
// the input is cut into calls of Write. An error of the underlying writer is
// permanent until Reset. It is not safe for concurrent use, and the zero Writer
// cannot be used.
type Writer struct{ w deflate.Writer }

// NewWriter returns a Writer on w at a level from 0 to 12.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	z := &Writer{}
	if err := z.w.Init(deflate.Zlib, w, level, writerOptions(opts).opt); err != nil {
		return nil, err
	}
	return z, nil
}

// Reset starts a new stream on w, keeping the level, options and buffers. It
// does not allocate.
func (z *Writer) Reset(w io.Writer) { z.w.Reset(w) }

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) { return z.w.Write(p) }

// Flush writes out all input so far, so that a reader can decode it (a sync
// flush: the output ends with an empty stored block).
func (z *Writer) Flush() error { return z.w.Flush(false) }

// FullFlush is Flush, after which nothing refers back to earlier data.
func (z *Writer) FullFlush() error { return z.w.Flush(true) }

// Close ends the stream. It does not close the underlying writer. Closing again
// does nothing.
func (z *Writer) Close() error { return z.w.Close() }

// Compress appends src, compressed as one stream, to dst. It does not allocate
// if dst has room for CompressBound(len(src)) bytes and no options are given. It
// is safe for concurrent use. The output is that of a Writer.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	return deflate.Compress(deflate.Zlib, dst, src, level, writerOptions(opts).opt, nil)
}

// CompressBound returns the most bytes Compress appends for n bytes of input, not
// counting a dictionary identifier.
func CompressBound(n int) int { return deflate.Bound(deflate.Zlib, n) }
