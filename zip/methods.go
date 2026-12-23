package zip

import (
	"errors"
	"io"

	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/xz"
	"recursiveai.org/go/onearchive/zstd"
)

// maxWriteDictionary is the largest dictionary the Writer declares for an
// LZMA or XZ entry, small enough that readers with tight limits open it. A
// Reader accepts more: each format's own default, as for Zstandard entries.
const maxWriteDictionary = 8 << 20

// Believed of the block and model coders when setting memory aside. Data that
// expands further is still decoded, as a stream.
const believedRatio = 1 << 12

var bzip2Codec = &codec{
	open: openBZip2, maxRatio: believedRatio,
	defaultLevel: bzip2.BestCompression, minLevel: bzip2.BestSpeed, maxLevel: bzip2.BestCompression,
	newEncoder: func(level int, _ *writerConfig) encoder {
		w, _ := bzip2.NewWriter(io.Discard, level) // the level is valid
		return &bzip2Encoder{w}
	},
	bound: func(n int64) int64 { return n + n/64 + 1024 },
}

type bzip2Decoder struct{ *bzip2.Reader }

func openBZip2(src io.Reader, in decodeInfo) decoder {
	// One stream is the whole of an entry's data.
	return bzip2Decoder{bzip2.NewReader(src, bzip2.WithLimits(in.inner()), bzip2.WithSingleStream())}
}

func (z bzip2Decoder) consumed() int64 { return z.InputOffset() }
func (z bzip2Decoder) unused() []byte  { return z.Buffered() }
func (z bzip2Decoder) release()        { _ = z.Close() }

type bzip2Encoder struct{ *bzip2.Writer }

func (z *bzip2Encoder) reset(dst io.Writer, _ int64, _ bool) error { z.Reset(dst); return nil }

// flagEOSMarker says that LZMA data ends with a marker (APPNOTE 4.4.4, bit 1).
const flagEOSMarker uint16 = 1 << 1

var lzmaCodec = &codec{
	open: openLZMA, maxRatio: believedRatio,
	defaultLevel: lzma.DefaultPreset, minLevel: 0, maxLevel: 9,
	flags: flagEOSMarker,
	newEncoder: func(level int, _ *writerConfig) encoder {
		return &lzmaEncoder{level: level}
	},
	bound: func(n int64) int64 { return n + n/32 + 1024 },
}

// lzmaHeaderLen is the length of what precedes the stream (APPNOTE 5.8.8): the
// version of the compressor, the size of the properties and the properties.
const lzmaHeaderLen = 4 + lzma.PropertiesSize

type lzmaDecoder struct {
	src io.Reader
	in  decodeInfo
	r   *lzma.Reader
	err error
}

func openLZMA(src io.Reader, in decodeInfo) decoder { return &lzmaDecoder{src: src, in: in} }

func (z *lzmaDecoder) start() error {
	var head [lzmaHeaderLen]byte
	if _, err := io.ReadFull(z.src, head[:]); err != nil {
		return headerEnd("lzma", err, "an LZMA version and properties")
	}
	if le16(head[2:]) != lzma.PropertiesSize {
		return &FormatError{Format: "lzma", Offset: 2, Expected: "properties of 5 bytes"}
	}
	p, err := lzma.ParseProperties(head[4:])
	if err != nil {
		return err
	}
	size := z.in.size
	if size < 0 && z.in.flags&flagEOSMarker == 0 {
		return &UnsupportedError{Format: format, Feature: "LZMA data with neither a size nor an end marker"}
	}
	opts := []lzma.ReaderOption{lzma.WithLimits(z.in.inner())}
	if z.in.trailing {
		opts = append(opts, lzma.WithTrailingData())
	}
	z.r, err = lzma.NewRawReader(z.src, p, size, opts...)
	return err
}

// headerEnd is the error for a method's header that could not be read whole.
func headerEnd(name string, err error, expected string) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &FormatError{Format: name, Offset: -1, Expected: expected, Err: io.ErrUnexpectedEOF}
	}
	return err
}

func (z *lzmaDecoder) Read(p []byte) (int, error) {
	if z.r == nil && z.err == nil {
		z.err = z.start()
	}
	if z.err != nil {
		return 0, z.err
	}
	return z.r.Read(p)
}

func (z *lzmaDecoder) consumed() int64 {
	if z.r == nil {
		return 0
	}
	return lzmaHeaderLen + z.r.InputOffset()
}

func (z *lzmaDecoder) unused() []byte {
	if z.r == nil {
		return nil
	}
	return z.r.Buffered()
}

func (z *lzmaDecoder) release() {
	if z.r != nil {
		_ = z.r.Close()
	}
}

type lzmaEncoder struct {
	level int
	w     *lzma.Writer
	dst   io.Writer
	begun bool
}

func (z *lzmaEncoder) reset(dst io.Writer, _ int64, _ bool) error {
	z.dst, z.begun = dst, false
	if z.w == nil {
		s, err := lzma.ResolveSettings(z.level)
		if err != nil {
			return err
		}
		w, err := lzma.NewRawWriter(dst, z.level, lzma.WithDictionarySize(min(s.DictionarySize, maxWriteDictionary)))
		if err != nil {
			return err
		}
		z.w = w
		return nil
	}
	z.w.Reset(dst)
	return nil
}

func (z *lzmaEncoder) begin() error {
	if z.begun {
		return nil
	}
	z.begun = true
	// Version 9.20 is what 7-Zip states.
	head, err := z.w.Properties().Append([]byte{9, 20, lzma.PropertiesSize, 0})
	if err != nil {
		return err
	}
	_, err = z.dst.Write(head)
	return err
}

func (z *lzmaEncoder) Write(p []byte) (int, error) {
	if err := z.begin(); err != nil {
		return 0, err
	}
	return z.w.Write(p)
}

func (z *lzmaEncoder) Close() error {
	if err := z.begin(); err != nil {
		return err
	}
	return z.w.Close()
}

var xzCodec = &codec{
	open: openXZ, maxRatio: believedRatio,
	defaultLevel: lzma.DefaultPreset, minLevel: 0, maxLevel: 9,
	newEncoder: func(level int, _ *writerConfig) encoder {
		return &xzEncoder{level: level}
	},
	bound: func(n int64) int64 { return n + n/32 + 1024 },
}

type xzDecoder struct{ *xz.Reader }

func openXZ(src io.Reader, in decodeInfo) decoder {
	opts := []xz.ReaderOption{xz.WithLimits(in.inner())}
	if in.trailing {
		opts = append(opts, xz.WithTrailingData())
	}
	return xzDecoder{xz.NewReader(src, opts...)}
}

func (z xzDecoder) consumed() int64 { return z.InputOffset() }
func (z xzDecoder) unused() []byte  { return z.Buffered() }
func (z xzDecoder) release()        { _ = z.Close() }

type xzEncoder struct {
	level int
	*xz.Writer
}

func (z *xzEncoder) reset(dst io.Writer, _ int64, _ bool) error {
	if z.Writer != nil {
		z.Writer.Reset(dst)
		return nil
	}
	s, err := lzma.ResolveSettings(z.level)
	if err != nil {
		return err
	}
	z.Writer, err = xz.NewWriter(dst, z.level, xz.WithLZMA(lzma.WithDictionarySize(min(s.DictionarySize, maxWriteDictionary))))
	return err
}

var zstdCodec = &codec{
	open: openZstd, maxRatio: believedRatio,
	defaultLevel: zstd.DefaultLevel, minLevel: zstd.MinLevel, maxLevel: zstd.MaxLevel,
	newEncoder: func(level int, _ *writerConfig) encoder {
		return &zstdEncoder{level: level}
	},
	bound: func(n int64) int64 { return n + n/128 + 1024 },
}

type zstdDecoder struct{ *zstd.Reader }

func openZstd(src io.Reader, in decodeInfo) decoder {
	var f *oneFrame
	if in.trailing {
		// The zstd reader goes on to what follows a frame, which here is not
		// its input. A forward reader's input can already look ahead.
		p, ok := src.(*peekReader)
		if !ok {
			p = &peekReader{r: src, step: firstStep}
		}
		f = &oneFrame{src: p}
		src = f
	}
	z := zstd.NewReader(src, zstd.WithLimits(in.inner()))
	if f != nil {
		f.r = z
	}
	return zstdDecoder{z}
}

func (z zstdDecoder) consumed() int64 { return z.InputOffset() }
func (z zstdDecoder) unused() []byte  { return nil } // it never reads past a frame
func (z zstdDecoder) release()        { _ = z.Close() }

// oneFrame ends a zstd reader's input where a frame is not followed by another,
// which is where the data of an entry of unknown length stops.
type oneFrame struct {
	src    *peekReader
	r      *zstd.Reader
	frames int
}

func (f *oneFrame) Read(p []byte) (int, error) {
	if n := f.r.Frames(); n != f.frames {
		f.frames = n
		b, err := f.src.peek(4)
		if err != nil {
			return 0, err
		}
		if len(b) < 4 || le32(b) != 0xFD2FB528 && le32(b)&^15 != 0x184D2A50 {
			return 0, io.EOF
		}
	}
	return f.src.Read(p)
}

type zstdEncoder struct {
	level int
	w     *zstd.Writer
}

func (z *zstdEncoder) reset(dst io.Writer, size int64, whole bool) error {
	var opts []zstd.WriterOption
	switch {
	case whole:
		// All the content is at hand, so the frame can state its size.
		opts = append(opts, zstd.WithContentSize(size))
	case size >= 0:
		opts = append(opts, zstd.WithoutContentSize(), zstd.WithSizeHint(size))
	default:
		opts = append(opts, zstd.WithoutContentSize())
	}
	// RFC 8878 3.1.1.1.2 asks no decoder for a window over 8 MiB.
	if z.level >= 20 {
		opts = append(opts, zstd.WithWindowLog(23))
	}
	w, err := zstd.NewWriter(dst, z.level, opts...)
	z.w = w
	return err
}

func (z *zstdEncoder) Write(p []byte) (int, error) { return z.w.Write(p) }

func (z *zstdEncoder) Close() error {
	err := z.w.Close()
	z.w = nil
	return err
}

// PPMd levels are 7-Zip's, 1 to 9.
const ppmdDefaultLevel = 5

var ppmdCodec = &codec{
	open: openPPMd, maxRatio: believedRatio,
	defaultLevel: ppmdDefaultLevel, minLevel: 1, maxLevel: 9,
	newEncoder: func(level int, cfg *writerConfig) encoder {
		return &ppmdEncoder{level: level, params: cfg.ppmd}
	},
	bound: func(n int64) int64 { return n + n/4 + 1024 },
}

type ppmdDecoder struct {
	src     io.Reader
	in      decodeInfo
	counted *byteAtATime // set when the data's end is found by its marker
	r       *ppmd.Reader
	err     error
}

func openPPMd(src io.Reader, in decodeInfo) decoder {
	z := &ppmdDecoder{src: src, in: in}
	// The model reads ahead and cannot say how far. When the input goes on past
	// the data it is handed out a byte at a time, so that none is taken.
	if in.trailing {
		z.counted = &byteAtATime{r: src}
		z.src, z.in.size = z.counted, -1
	}
	return z
}

func (z *ppmdDecoder) start() error {
	var head [ppmd.ZipHeaderSize]byte
	if _, err := io.ReadFull(z.src, head[:]); err != nil {
		return headerEnd("ppmd", err, "a PPMd parameter header")
	}
	p, err := ppmd.ParseZipHeader(head[:])
	if err != nil {
		return err
	}
	z.r, err = ppmd.NewReader(z.src, p, z.in.size, ppmd.WithLimits(z.in.inner()))
	return err
}

func (z *ppmdDecoder) Read(p []byte) (int, error) {
	if z.r == nil && z.err == nil {
		z.err = z.start()
	}
	if z.err != nil {
		return 0, z.err
	}
	return z.r.Read(p)
}

func (z *ppmdDecoder) consumed() int64 {
	if z.counted == nil {
		return -1
	}
	return z.counted.n
}

func (z *ppmdDecoder) unused() []byte { return nil }

func (z *ppmdDecoder) release() {
	if z.r != nil {
		_ = z.r.Close()
	}
}

type byteAtATime struct {
	r io.Reader
	n int64
}

func (b *byteAtATime) Read(p []byte) (int, error) {
	n, err := b.r.Read(p[:min(len(p), 1)])
	b.n += int64(n)
	return n, err
}

type ppmdEncoder struct {
	level  int
	params *ppmd.Params // nil for those of the level
	w      *ppmd.Writer
	head   []byte // not yet written
	dst    io.Writer
}

// parameters are those of an entry of size bytes, which may be -1.
func (z *ppmdEncoder) parameters(size int64) ppmd.Params {
	if z.params != nil {
		p := *z.params
		p.Variant = ppmd.VariantI
		return p
	}
	// No more model memory than the content can use.
	return ppmd.LevelParams(ppmd.VariantI, z.level).ForSize(size)
}

func (z *ppmdEncoder) reset(dst io.Writer, size int64, _ bool) (err error) {
	p := z.parameters(size)
	z.dst = dst
	if z.head, err = p.AppendZipHeader(z.head[:0]); err != nil {
		return err
	}
	if z.w == nil {
		z.w, err = ppmd.NewWriter(dst, p)
		return err
	}
	return z.w.ResetParams(dst, p)
}

func (z *ppmdEncoder) begin() error {
	if len(z.head) == 0 {
		return nil
	}
	_, err := z.dst.Write(z.head)
	z.head = z.head[:0]
	return err
}

func (z *ppmdEncoder) Write(p []byte) (int, error) {
	if err := z.begin(); err != nil {
		return 0, err
	}
	return z.w.Write(p)
}

func (z *ppmdEncoder) Close() error {
	if err := z.begin(); err != nil {
		return err
	}
	return z.w.Close()
}
