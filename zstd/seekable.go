package zstd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/xxhash"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

const (
	// DefaultFrameSize is the content of each frame of a seekable file unless
	// WithFrameSize says otherwise.
	DefaultFrameSize = 1 << 20
	// MaxFrameSize is the most content a SeekableWriter puts in one frame.
	MaxFrameSize = 1 << 30
)

type seekableConfig struct {
	frameSize   int
	noChecksums bool
	frame       []WriterOption
	invalid     error
}

// SeekableOption configures the writing of a seekable file.
type SeekableOption func(*seekableConfig)

// WithFrameSize sets how much content each frame holds, from 1 to MaxFrameSize
// bytes; the default is DefaultFrameSize. A read decodes whole frames, so small
// ones make reads cheaper and the file larger.
func WithFrameSize(n int) SeekableOption {
	return func(c *seekableConfig) {
		if n < 1 || n > MaxFrameSize {
			c.invalid = errors.New("zstd: frame size must be from 1 to " + strconv.Itoa(MaxFrameSize) + ", not " + strconv.Itoa(n))
		}
		c.frameSize = n
	}
}

// WithoutSeekTableChecksums leaves the checksum of each frame's content out of
// the seek table. By default the table has them.
func WithoutSeekTableChecksums() SeekableOption {
	return func(c *seekableConfig) { c.noChecksums = true }
}

// WithFrameOptions sets the options each frame is compressed with.
// WithContentSize cannot be used: each frame's size is its own.
func WithFrameOptions(opts ...WriterOption) SeekableOption {
	return func(c *seekableConfig) { c.frame = append(c.frame, opts...) }
}

func newSeekableConfig(level int, opts []SeekableOption) (seekableConfig, error) {
	c := seekableConfig{frameSize: DefaultFrameSize}
	for _, o := range opts {
		o(&c)
	}
	if c.invalid != nil {
		return c, core.Invalid(c.invalid)
	}
	frame, err := newWriterConfig(level, c.frame)
	if err == nil && frame.contentSize >= 0 {
		err = core.Invalid(errors.New("zstd: a seekable file cannot declare one content size for its frames"))
	}
	return c, err
}

// SeekableWriter writes a seekable file: frames that can each be decoded on
// their own, then the seek table. Any Zstandard decoder reads the file from
// start to end. It is not safe for concurrent use.
type SeekableWriter struct {
	w      io.Writer
	cfg    seekableConfig
	level  int
	table  zstdcore.SeekTableBuilder
	buf    []byte // the content of the frame being gathered
	out    []byte
	in, n  int64
	closed bool
	err    error
}

// NewSeekableWriter returns a SeekableWriter that compresses to w at level, as
// NewWriter takes it. It holds the content of one frame at a time. Close must
// be called: it writes the seek table. The bytes depend only on the content,
// the level, the options and where EndFrame is called.
func NewSeekableWriter(w io.Writer, level int, opts ...SeekableOption) (*SeekableWriter, error) {
	cfg, err := newSeekableConfig(level, opts)
	if err != nil {
		return nil, err
	}
	z := &SeekableWriter{cfg: cfg, level: level, table: *zstdcore.NewSeekTableBuilder(!cfg.noChecksums)}
	z.Reset(w)
	return z, nil
}

// Reset discards the state of z, so that it writes a new file to w with the
// same level and options.
func (z *SeekableWriter) Reset(w io.Writer) {
	z.w, z.in, z.n, z.closed, z.err = w, 0, 0, false, nil
	z.buf = z.buf[:0]
	z.table.Reset()
}

// Write implements io.Writer.
func (z *SeekableWriter) Write(p []byte) (int, error) {
	return z.WriteContext(context.Background(), p)
}

// WriteContext is Write, stopping with the context's error when ctx is done.
// The file cannot be continued after that: the writer needs a Reset.
func (z *SeekableWriter) WriteContext(ctx context.Context, p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	if z.closed {
		return 0, errClosedWriter
	}
	n := 0
	for len(p) > 0 {
		k := min(len(p), z.cfg.frameSize-len(z.buf))
		if len(z.buf) == 0 && k == z.cfg.frameSize {
			// A whole frame needs no copy.
			if err := z.frame(ctx, p[:k]); err != nil {
				return n, err
			}
		} else {
			z.buf = append(z.buf, p[:k]...)
			if len(z.buf) == z.cfg.frameSize {
				if err := z.EndFrameContext(ctx); err != nil {
					return n, err
				}
			}
		}
		p = p[k:]
		n += k
		z.in += int64(k)
	}
	return n, nil
}

// EndFrame ends the frame being gathered, so that what follows starts a new
// one. It does nothing if there is no content waiting.
func (z *SeekableWriter) EndFrame() error {
	return z.EndFrameContext(context.Background())
}

// EndFrameContext is EndFrame, stopping like WriteContext when ctx is done.
func (z *SeekableWriter) EndFrameContext(ctx context.Context) error {
	if z.err != nil {
		return z.err
	}
	if z.closed {
		return errClosedWriter
	}
	if len(z.buf) == 0 {
		return nil
	}
	if err := z.frame(ctx, z.buf); err != nil {
		return err
	}
	z.buf = z.buf[:0]
	return nil
}

// frame compresses content as a frame, writes it and lists it.
func (z *SeekableWriter) frame(ctx context.Context, content []byte) error {
	out, err := CompressContext(ctx, z.out[:0], content, z.level, z.cfg.frame...)
	if err == nil {
		z.out = out
		var sum uint32
		if !z.cfg.noChecksums {
			sum = uint32(xxhash.Sum64(content, 0))
		}
		err = z.table.Add(int64(len(out)), int64(len(content)), sum)
	}
	if err == nil {
		err = z.send(out)
	}
	z.err = err
	return err
}

func (z *SeekableWriter) send(b []byte) error {
	n, err := z.w.Write(b)
	z.n += int64(n)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	return err
}

// Close ends the last frame and writes the seek table. It does not close the
// underlying writer. Closing again does nothing; writing again needs a Reset.
func (z *SeekableWriter) Close() error {
	return z.CloseContext(context.Background())
}

// CloseContext is Close, stopping like WriteContext when ctx is done.
func (z *SeekableWriter) CloseContext(ctx context.Context) error {
	if z.err != nil || z.closed {
		return z.err
	}
	if err := z.EndFrameContext(ctx); err != nil {
		return err
	}
	z.out = z.table.Append(z.out[:0])
	if z.err = z.send(z.out); z.err != nil {
		return z.err
	}
	z.closed = true
	z.buf, z.out = nil, nil
	return nil
}

// BytesIn returns the content accepted so far.
func (z *SeekableWriter) BytesIn() int64 { return z.in }

// BytesOut returns the bytes written to the underlying writer so far.
func (z *SeekableWriter) BytesOut() int64 { return z.n }

// Frames returns the number of frames written so far.
func (z *SeekableWriter) Frames() int { return z.table.Len() }

// CompressSeekable appends to dst a seekable file that holds src, compressed at
// level. On an error dst is returned as it was.
func CompressSeekable(dst, src []byte, level int, opts ...SeekableOption) ([]byte, error) {
	return CompressSeekableContext(context.Background(), dst, src, level, opts...)
}

// CompressSeekableContext is CompressSeekable, stopping with the context's
// error when ctx is done.
func CompressSeekableContext(ctx context.Context, dst, src []byte, level int, opts ...SeekableOption) ([]byte, error) {
	out := bytes.NewBuffer(dst)
	z, err := NewSeekableWriter(out, level, opts...)
	if err != nil {
		return dst, err
	}
	if _, err := z.WriteContext(ctx, src); err != nil {
		return dst, err
	}
	if err := z.CloseContext(ctx); err != nil {
		return dst, err
	}
	return out.Bytes(), nil
}

// SeekableReader reads the content of a seekable file at any offset, decoding
// only the frames a read touches. ReadAt and Verify may be called concurrently;
// Read and Seek share a position and may not.
type SeekableReader struct {
	r     io.ReaderAt
	cfg   readerConfig
	table *SeekTable
	pos   int64

	mu     sync.Mutex
	cached int // the frame in cache, -1 if none
	cache  []byte

	frames, bytes atomic.Int64
}

// NewSeekableReader reads the seek table of the file of size bytes in r, as
// ReadSeekTable does, and returns a reader of its content. It does not take
// ownership of r.
//
// Each frame decoded is checked against the size, and unless WithoutChecksum is
// given the checksums, that the table and the frame give. The Limits of
// WithLimits apply to the table and to the decoding of a frame; MaxWindowSize
// defaults here to the most content a frame may have, and MaxTotalSize bounds
// only DecompressSeekable and DecompressRange.
func NewSeekableReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*SeekableReader, error) {
	cfg := newReaderConfig(opts)
	// The table says where each frame ends.
	cfg.single = false
	t, err := readSeekTable(r, size, cfg.limits)
	if err != nil {
		return nil, err
	}
	if cfg.limits.MaxWindowSize == 0 {
		cfg.limits.MaxWindowSize = max(DefaultMaxWindowSize, core.Resolve(cfg.limits.MaxEntrySize, DefaultMaxSeekFrameSize))
	}
	return &SeekableReader{r: r, cfg: cfg, table: t, cached: -1}, nil
}

// Table returns the seek table.
func (s *SeekableReader) Table() *SeekTable { return s.table }

// Size returns the length of the content.
func (s *SeekableReader) Size() int64 { return s.table.Size() }

// FramesDecoded returns how many times a frame has been decoded.
func (s *SeekableReader) FramesDecoded() int64 { return s.frames.Load() }

// CompressedBytesDecoded returns the compressed size of the frames decoded,
// each counted every time.
func (s *SeekableReader) CompressedBytesDecoded() int64 { return s.bytes.Load() }

// decode decodes and checks frame i.
func (s *SeekableReader) decode(i int) ([]byte, error) {
	f := s.table.Frame(i)
	src, err := core.ReadSection(seekFormat, s.r, f.CompressedOffset, f.CompressedSize)
	if err != nil {
		return nil, err
	}
	s.frames.Add(1)
	s.bytes.Add(f.CompressedSize)

	// The table's size bounds the output: one byte more shows it is wrong.
	cfg := s.cfg
	cfg.limits.MaxTotalSize = f.Size + 1
	d := newFrame(&cfg)
	defer d.release()
	// Reserve no more than the input could plausibly fill.
	out, err := d.all(slices.Grow([]byte(nil), int(min(f.Size, 1<<20+255*f.CompressedSize))+slack), src)
	wrongSize := func() error {
		return seekError(f.CompressedOffset, "a frame with the content size the seek table gives, "+strconv.FormatInt(f.Size, 10))
	}
	if err != nil {
		var limit *LimitError
		var format *FormatError
		switch {
		case errors.As(err, &limit) && limit.Limit == "MaxTotalSize":
			return nil, wrongSize()
		case errors.As(err, &format):
			format.Format = seekFormat
			format.Offset += f.CompressedOffset
		}
		return nil, err
	}
	if int64(len(out)) != f.Size {
		return nil, wrongSize()
	}
	if s.table.HasChecksums() && !s.cfg.skipChecksum && uint32(xxhash.Sum64(out, 0)) != f.Checksum {
		return nil, &ChecksumError{Format: seekFormat, Offset: f.CompressedOffset, Checksum: "XXH64"}
	}
	return out, nil
}

// load returns the content of frame i, keeping the last one decoded. The
// result must not be changed.
func (s *SeekableReader) load(i int) ([]byte, error) {
	s.mu.Lock()
	if s.cached == i {
		defer s.mu.Unlock()
		return s.cache, nil
	}
	s.mu.Unlock()
	out, err := s.decode(i)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cached, s.cache = i, out
	s.mu.Unlock()
	return out, nil
}

// ReadAt implements io.ReaderAt over the content.
func (s *SeekableReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errNegativeOffset
	}
	n := 0
	for n < len(p) {
		i := s.table.Find(off)
		if i < 0 {
			return n, io.EOF
		}
		content, err := s.load(i)
		if err != nil {
			return n, err
		}
		k := copy(p[n:], content[off-s.table.Frame(i).Offset:])
		n += k
		off += int64(k)
	}
	return n, nil
}

var errNegativeOffset = errors.New("zstd: negative offset")

// Read implements io.Reader, from the position Seek sets.
func (s *SeekableReader) Read(p []byte) (int, error) {
	if s.pos >= s.Size() {
		return 0, io.EOF
	}
	n, err := s.ReadAt(p, s.pos)
	s.pos += int64(n)
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

// Seek implements io.Seeker over the content. A position past the end is
// allowed; a Read there returns io.EOF.
func (s *SeekableReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += s.pos
	case io.SeekEnd:
		offset += s.Size()
	default:
		return s.pos, errors.New("zstd: invalid whence")
	}
	if offset < 0 {
		return s.pos, errNegativeOffset
	}
	s.pos = offset
	return offset, nil
}

// Verify decodes and checks every frame, those without content included.
func (s *SeekableReader) Verify() error {
	return s.VerifyContext(context.Background())
}

// VerifyContext is Verify, stopping with the context's error when ctx is done.
func (s *SeekableReader) VerifyContext(ctx context.Context) error {
	for i := range s.table.Len() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := s.decode(i); err != nil {
			return err
		}
	}
	return nil
}

// DecompressSeekable appends the whole content of the seekable file src to dst,
// checking each frame against the seek table. The output is limited to 1 GiB
// unless WithLimits says otherwise. On an error dst is returned as it was.
// Decompress also reads a seekable file, without looking at its table.
func DecompressSeekable(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	return decompressRange(dst, src, 0, -1, opts)
}

// DecompressRange appends length bytes of the content of the seekable file src,
// starting at offset, to dst, decoding only the frames that hold them. A range
// that runs past the end is cut short. The output is limited as for
// DecompressSeekable.
func DecompressRange(dst, src []byte, offset, length int64, opts ...ReaderOption) ([]byte, error) {
	if length < 0 {
		return dst, errors.New("zstd: negative length")
	}
	return decompressRange(dst, src, offset, length, opts)
}

// decompressRange is DecompressRange, with a negative length meaning to the end.
func decompressRange(dst, src []byte, offset, length int64, opts []ReaderOption) ([]byte, error) {
	if offset < 0 {
		return dst, errNegativeOffset
	}
	s, err := NewSeekableReader(bytes.NewReader(src), int64(len(src)), opts...)
	if err != nil {
		return dst, err
	}
	left := max(s.Size()-offset, 0)
	if length >= 0 {
		left = min(left, length)
	}
	if max := core.Resolve(s.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize); left > max {
		return dst, &LimitError{Format: seekFormat, Limit: "MaxTotalSize", Max: max, Value: left}
	}
	out := dst
	for left > 0 {
		i := s.table.Find(offset)
		content, err := s.load(i)
		if err != nil {
			return dst, err
		}
		part := content[offset-s.table.Frame(i).Offset:]
		part = part[:min(int64(len(part)), left)]
		out = append(out, part...)
		offset += int64(len(part))
		left -= int64(len(part))
	}
	return out, nil
}
