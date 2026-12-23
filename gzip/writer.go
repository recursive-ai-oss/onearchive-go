package gzip

import (
	"errors"
	"io"
	"math"
	"strings"

	"recursiveai.org/go/onearchive/internal/core"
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
	opt    deflate.EncodeOptions
	header *Header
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

// WithHeader sets the header of every member, as given: an OS of 0 means FAT,
// not the default OSUnknown.
func WithHeader(h Header) WriterOption {
	return func(c *writerConfig) { c.header = &h }
}

// Writer compresses to an io.Writer, one member from NewWriter or Reset to
// Close. It buffers up to 128 KiB of input
// (512 KiB at levels 10 to 12), and the same bytes come out however
// the input is cut into calls of Write. An error of the underlying writer is
// permanent until Reset. It is not safe for concurrent use, and the zero Writer
// cannot be used.
type Writer struct {
	// Header is written at the first Write, Flush or Close; change it before
	// that. Reset restores it to what the options gave.
	Header

	w        deflate.Writer
	initial  Header
	prepared bool
}

// NewWriter returns a Writer on w at a level from 0 to 12. Without WithHeader
// the header has no name, comment, extra field or time, and OS is OSUnknown.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	c := writerOptions(opts)
	z := &Writer{initial: Header{OS: OSUnknown}}
	if c.header != nil {
		z.initial = *c.header
	}
	if err := z.w.Init(deflate.Gzip, w, level, c.opt); err != nil {
		return nil, err
	}
	z.Header = z.initial
	return z, nil
}

// Reset starts a new member on w, keeping the level, options and buffers. It
// does not allocate.
func (z *Writer) Reset(w io.Writer) {
	z.w.Reset(w)
	z.Header, z.prepared = z.initial, false
}

func (z *Writer) prepare() error {
	if z.prepared {
		return nil
	}
	h, err := rawHeader(&z.Header)
	if err != nil {
		return err
	}
	z.w.Header, z.prepared = h, true
	return nil
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	if err := z.prepare(); err != nil {
		return 0, err
	}
	return z.w.Write(p)
}

// Flush writes out all input so far, so that a reader can decode it (a sync
// flush).
func (z *Writer) Flush() error {
	if err := z.prepare(); err != nil {
		return err
	}
	return z.w.Flush(false)
}

// FullFlush is Flush, after which nothing refers back to earlier data.
func (z *Writer) FullFlush() error {
	if err := z.prepare(); err != nil {
		return err
	}
	return z.w.Flush(true)
}

// Close ends the member. It does not close the underlying writer. Closing again
// does nothing.
func (z *Writer) Close() error {
	if err := z.prepare(); err != nil {
		return err
	}
	return z.w.Close()
}

// rawHeader converts a header to its stored form.
func rawHeader(h *Header) (deflate.GzipHeader, error) {
	g := deflate.GzipHeader{OS: h.OS, Extra: h.Extra}
	if h.Text {
		g.Flags |= deflate.FlagText
	}
	if h.HeaderCRC {
		g.Flags |= deflate.FlagHCRC
	}
	if len(h.Extra) > 0xFFFF {
		return g, core.Invalid(errors.New("gzip: extra field longer than 65535 bytes"))
	}
	if !h.ModTime.IsZero() {
		if t := h.ModTime.Unix(); t > 0 && t <= math.MaxUint32 {
			g.ModTime = uint32(t)
		}
	}
	var err error
	if h.Name != "" || h.Flags&deflate.FlagName != 0 {
		if g.Name, err = toLatin1(h.Name); err != nil {
			return g, err
		}
	}
	if h.Comment != "" || h.Flags&deflate.FlagComment != 0 {
		g.Comment, err = toLatin1(h.Comment)
	}
	return g, err
}

func toLatin1(s string) ([]byte, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return nil, core.Invalid(errors.New("gzip: header text contains a zero byte"))
	}
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xFF {
			return nil, core.Invalid(errors.New("gzip: header text is not ISO 8859-1"))
		}
		b = append(b, byte(r))
	}
	return b, nil
}

// Compress appends src, compressed as one member, to dst. It does not allocate
// if dst has room for CompressBound(len(src)) bytes and no options are given. It
// is safe for concurrent use. The output is that of a Writer.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	c := writerOptions(opts)
	if c.header == nil {
		return deflate.Compress(deflate.Gzip, dst, src, level, c.opt, nil)
	}
	h, err := rawHeader(c.header)
	if err != nil {
		return dst, err
	}
	return deflate.Compress(deflate.Gzip, dst, src, level, c.opt, &h)
}

// CompressBound returns the most bytes Compress appends for n bytes of input,
// not counting the header's name, comment and extra field.
func CompressBound(n int) int { return deflate.Bound(deflate.Gzip, n) }
