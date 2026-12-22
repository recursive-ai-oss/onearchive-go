package zstd

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"sync"

	"recursiveai.org/go/onearchive/internal/xxhash"
)

// ErrContentSize reports that the input of a Writer or of Compress does not
// have the length declared with WithContentSize.
var ErrContentSize = errors.New("zstd: input length differs from the declared content size")

var errClosedWriter = errors.New("zstd: write to a closed Writer")

type writerConfig struct {
	windowLog      int
	checksum       bool
	noContentSize  bool
	noDictionaryID bool
	contentSize    int64 // -1: not declared
	sizeHint       int64 // -1: none
	dict           *Dictionary
	longDistance   bool
	long           LongDistance
	jobSize        int // 0: none; AutoJobSize
	overlap        int // -1: the default
	workers        int // 0: GOMAXPROCS
	invalid        error
}

// WriterOption configures compression.
type WriterOption func(*writerConfig)

// WithWindowLog sets how far back matches may reach, as a power of two from 10
// to 31, in place of what the level chooses. 0, the default, leaves it to the
// level. A frame with a window over 8 MiB needs a decoder told to accept it.
// Matches never reach farther than 1 GiB.
func WithWindowLog(n int) WriterOption {
	return func(c *writerConfig) {
		if n != 0 && (n < 10 || n > 31) {
			c.invalid = errors.New("zstd: window log must be 0 or from 10 to 31, not " + strconv.Itoa(n))
		}
		c.windowLog = n
	}
}

// WithChecksum ends each frame with a checksum of its content. By default
// frames have none.
func WithChecksum() WriterOption {
	return func(c *writerConfig) { c.checksum = true }
}

// WithContentSize declares the length of the content of each frame, which is
// then written in its header. Writing more, or closing after less, fails with
// ErrContentSize. A negative length is an error. Compress knows the length and
// writes it without being told.
func WithContentSize(n int64) WriterOption {
	return func(c *writerConfig) {
		if n < 0 {
			c.invalid = ErrContentSize
		}
		c.contentSize = n
	}
}

// WithoutContentSize leaves the content size out of frame headers.
func WithoutContentSize() WriterOption {
	return func(c *writerConfig) { c.noContentSize = true }
}

// WithSizeHint tells a Writer roughly how long the content is, so that it
// chooses its window and tables as for that size. Nothing is written to the
// header about it, and longer content is still compressed correctly. A declared
// content size takes precedence, and a negative hint is ignored.
func WithSizeHint(n int64) WriterOption {
	return func(c *writerConfig) { c.sizeHint = max(n, -1) }
}

// WithWriterDictionary compresses with a dictionary. The reader needs the same
// one. The dictionary's id, if not 0, is written in the frame header.
func WithWriterDictionary(d *Dictionary) WriterOption {
	return func(c *writerConfig) { c.dict = d }
}

// WithoutDictionaryID leaves the dictionary's id out of frame headers.
func WithoutDictionaryID() WriterOption {
	return func(c *writerConfig) { c.noDictionaryID = true }
}

func newWriterConfig(level int, opts []WriterOption) (writerConfig, error) {
	c := writerConfig{contentSize: -1, sizeHint: -1, overlap: -1}
	for _, o := range opts {
		o(&c)
	}
	if level < MinLevel || level > MaxLevel {
		return c, errors.New("zstd: invalid compression level " + strconv.Itoa(level))
	}
	return c, c.invalid
}

// encoder is the state of one frame being compressed, shared by Compress and
// Writer.
type encoder struct {
	cfg    writerConfig
	p      params
	single bool // the header has no window descriptor
	window int  // how far back matches reach, and the history kept
	block  int  // the longest block
	match  matcher
	blocks blockWriter
	sum    xxhash.State64
	joined []byte // Compress: the dictionary followed by the input

	maxDist int          // the farthest back a match may be
	long    *longMatcher // nil without long-distance matching
	longs   longMatcher  // the matcher long points to
	found   []longMatch

	jobSize  int // 0 without jobs
	overlap  int
	jobsDone int
	dictEnd  int // where the content starts in the window, after a dictionary
}

var encoders = sync.Pool{New: func() any { return new(encoder) }}

func putEncoder(e *encoder) {
	// The pool is for the usual levels: the tables of the highest are large.
	if cap(e.match.hash)+cap(e.match.chain) > 1<<23 {
		e.match.hash, e.match.chain = nil, nil
	}
	if cap(e.longs.table) > 1<<20 {
		e.longs.table = nil
	}
	e.long = nil
	// Drop the references to the dictionary, which the pool must not keep alive.
	e.cfg = writerConfig{}
	e.blocks.blockState, e.blocks.next = blockState{}, blockState{}
	encoders.Put(e)
}

// windowLogFor returns the window log that replaces the level's for content of
// size bytes, -1 if unknown; 0 leaves the level's.
func (c *writerConfig) windowLogFor(size int64) int {
	if c.windowLog != 0 || !c.longDistance {
		return c.windowLog
	}
	if size >= 0 && size < 1<<defaultLongWindowLog {
		return max(10, bits.Len64(uint64(max(size-1, 0))))
	}
	return defaultLongWindowLog
}

// sizing returns the length the parameters of a frame of size bytes, -1 if
// unknown, are chosen for: the dictionary included.
func (c *writerConfig) sizing(size int64) int64 {
	if size < 0 {
		size = c.sizeHint
	}
	if size >= 0 && c.dict != nil {
		size += int64(len(c.dict.content))
		if size < 0 {
			size = math.MaxInt64
		}
	}
	return size
}

// begin prepares e for a frame of size bytes, -1 if unknown, cut into jobs of
// jobSize bytes, 0 for none.
func (e *encoder) begin(cfg writerConfig, level int, size int64, jobSize int) {
	e.cfg = cfg
	dictLen := 0
	if cfg.dict != nil {
		dictLen = len(cfg.dict.content)
	}
	sizing := cfg.sizing(size)
	e.p = levelParams(level, sizing, cfg.windowLogFor(sizing))
	headerLog := e.p.windowLog
	if size < 0 && cfg.sizeHint >= 0 && cfg.windowLog == 0 {
		// The hint may be wrong: do not tie the blocks to it.
		headerLog = max(headerLog, 17)
		e.p.windowLog = headerLog
	}
	e.window = int(min(uint64(1)<<headerLog, maxDistance))
	e.single = size >= 0 && !cfg.noContentSize && uint64(size) <= uint64(1)<<headerLog
	e.block = min(e.window, maxBlockSize)
	e.maxDist = e.window
	if e.single {
		// Everything before a position of a single segment is within reach,
		// the dictionary included.
		e.maxDist = int(min(size+int64(dictLen), maxDistance))
	}
	e.long = nil
	if cfg.longDistance {
		e.long = &e.longs
		e.long.reset(cfg.long, int(e.p.windowLog), sizing, e.maxDist, dictLen)
	}
	e.jobSize, e.jobsDone, e.dictEnd = jobSize, 0, dictLen
	if jobSize == 0 {
		// Jobs have matchers and block writers of their own.
		e.match.reset(e.p, e.maxDist)
		e.blocks.reset(cfg.dict)
	} else {
		e.overlap = cfg.overlap
		if e.overlap < 0 {
			e.overlap = min(e.window/8, 1<<20)
		}
		e.overlap = min(e.overlap, e.window)
	}
	if cfg.checksum {
		e.sum.Reset(0)
	}
}

// header appends the frame header (RFC 8878 3.1.1.1); size is -1 if unknown.
func (e *encoder) header(dst []byte, size int64) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, frameMagic)
	at := len(dst)
	var fhd byte
	if e.cfg.checksum {
		fhd |= 0x04
	}
	dst = append(dst, 0)
	if e.single {
		fhd |= 0x20
	} else {
		dst = append(dst, (e.p.windowLog-10)<<3)
	}
	if d := e.cfg.dict; d != nil && d.id != 0 && !e.cfg.noDictionaryID {
		switch {
		case d.id < 1<<8:
			fhd |= 1
			dst = append(dst, byte(d.id))
		case d.id < 1<<16:
			fhd |= 2
			dst = binary.LittleEndian.AppendUint16(dst, uint16(d.id))
		default:
			fhd |= 3
			dst = binary.LittleEndian.AppendUint32(dst, d.id)
		}
	}
	if size >= 0 && !e.cfg.noContentSize {
		switch {
		case size < 256 && e.single:
			dst = append(dst, byte(size))
		case size >= 256 && size < 256+1<<16:
			fhd |= 1 << 6
			dst = binary.LittleEndian.AppendUint16(dst, uint16(size-256))
		case uint64(size) <= math.MaxUint32:
			fhd |= 2 << 6
			dst = binary.LittleEndian.AppendUint32(dst, uint32(size))
		default:
			fhd |= 3 << 6
			dst = binary.LittleEndian.AppendUint64(dst, uint64(size))
		}
	}
	dst[at] = fhd
	return dst
}

func appendBlockHeader(dst []byte, kind, size int, last bool) []byte {
	v := kind<<1 | size<<3
	if last {
		v |= 1
	}
	return append(dst, byte(v), byte(v>>8), byte(v>>16))
}

// appendBlock appends the block that holds win[start:], at most e.block bytes,
// whose history is win[:start].
func (e *encoder) appendBlock(dst, win []byte, start int, last bool) []byte {
	var long []longMatch
	if e.long != nil {
		e.found = e.long.find(win, start, e.found[:0])
		long = e.found
	}
	return e.appendMatched(dst, win, start, long, last)
}

// appendMatched is appendBlock with the block's long-distance matches.
func (e *encoder) appendMatched(dst, win []byte, start int, long []longMatch, last bool) []byte {
	b := win[start:]
	n := len(b)
	if e.cfg.checksum {
		e.sum.Write(b)
	}
	if n >= 2 && allEqual(b) {
		return append(appendBlockHeader(dst, blockRLE, n, last), b[0])
	}
	if n > 0 {
		s := &e.blocks.store
		s.reset()
		e.match.find(win, start, e.blocks.rep, long, s)
		at := len(dst)
		dst = append(dst, 0, 0, 0)
		var ok bool
		if dst, ok = e.blocks.compress(dst, n, e.p.rawLiterals); ok {
			e.blocks.commit()
			appendBlockHeader(dst[:at], blockCompressed, len(dst)-at-3, last)
			return dst
		}
		dst = dst[:at]
	}
	return append(appendBlockHeader(dst, blockRaw, n, last), b...)
}

func allEqual(b []byte) bool {
	for _, c := range b[1:] {
		if c != b[0] {
			return false
		}
	}
	return true
}

// trailer appends what follows the last block.
func (e *encoder) trailer(dst []byte) []byte {
	if e.cfg.checksum {
		dst = binary.LittleEndian.AppendUint32(dst, uint32(e.sum.Sum64()))
	}
	return dst
}

// slide reports how far the history of win, of which pos bytes are compressed,
// has to move towards the front, and moves the matcher's positions.
func (e *encoder) slide(pos int) int {
	// The history moves by whole windows once two have gathered. Compress and
	// Writer move at the same positions, so they find the same matches.
	if pos/2 < e.window {
		return 0
	}
	e.match.slide(e.window)
	if e.long != nil {
		e.long.slide(e.window)
	}
	e.dictEnd = max(e.dictEnd-e.window, 0)
	return e.window
}

// CompressBound returns the most bytes Compress can append for an input of n
// bytes with the same options.
func CompressBound(n int, opts ...WriterOption) int {
	cfg, _ := newWriterConfig(0, opts)
	block := maxBlockSize
	if cfg.windowLog >= 10 && cfg.windowLog < 17 {
		block = 1 << cfg.windowLog
	}
	// A header, a checksum, and three bytes for each block beside its content.
	return maxHeader + 4 + n + 3*(n/block+1)
}

// Compress appends to dst a frame that holds src, compressed at level: 1 to
// MaxLevel, 0 for DefaultLevel, or a negative level down to MinLevel. The frame
// declares its content size. Levels 20 and above may need a window over 8 MiB
// for long inputs, which a decoder has to be told to accept (see WithLimits).
// dst must not overlap src. On an error, which only
// an invalid level or option gives, dst is returned as it was.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	return CompressContext(context.Background(), dst, src, level, opts...)
}

// CompressContext is Compress, stopping with the context's error when ctx is
// done. It then returns dst as it was.
func CompressContext(ctx context.Context, dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	cfg, err := newWriterConfig(level, opts)
	if err != nil {
		return dst, err
	}
	if cfg.contentSize >= 0 && cfg.contentSize != int64(len(src)) {
		return dst, ErrContentSize
	}
	if err := ctx.Err(); err != nil {
		return dst, err
	}
	e := encoders.Get().(*encoder)
	defer putEncoder(e)
	jobSize := cfg.jobLength(level, cfg.sizing(int64(len(src))))
	if len(src) <= jobSize {
		jobSize = 0
	}
	e.begin(cfg, level, int64(len(src)), jobSize)
	out := slices.Grow(dst, min(len(src)/2, 64<<20)+32)
	out = e.header(out, int64(len(src)))
	data, pos := src, 0
	if d := cfg.dict; d != nil {
		e.joined = append(append(e.joined[:0], d.content...), src...)
		data, pos = e.joined, len(d.content)
		if jobSize == 0 {
			e.prime(data[:pos])
		}
	}
	if jobSize != 0 {
		if out, err = e.runJobs(ctx, out, data, pos, true); err != nil {
			return dst, err
		}
	} else {
		for {
			if err := ctx.Err(); err != nil {
				return dst, err
			}
			end := min(pos+e.block, len(data))
			last := end == len(data)
			out = e.appendBlock(out, data[:end:end], pos, last)
			pos = end
			if last {
				break
			}
			delta := e.slide(pos)
			data, pos = data[delta:], pos-delta
		}
	}
	if cap(e.joined) > 8<<20 {
		e.joined = nil
	}
	return e.trailer(out), nil
}

// AppendSkippableFrame appends a skippable frame holding data, which decoders
// pass over (RFC 8878 3.1.2). variant, from 0 to 15, is the low four bits of
// the magic number; data is at most 4 GiB - 1.
func AppendSkippableFrame(dst []byte, variant int, data []byte) ([]byte, error) {
	if variant < 0 || variant > 15 {
		return dst, errors.New("zstd: skippable frame variant must be from 0 to 15")
	}
	if uint64(len(data)) > math.MaxUint32 {
		return dst, errors.New("zstd: skippable frame data too long")
	}
	dst = binary.LittleEndian.AppendUint32(dst, skippableMagic+uint32(variant))
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(data)))
	return append(dst, data...), nil
}
