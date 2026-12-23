package lzip

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"runtime"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
	"recursiveai.org/go/onearchive/lzma"
)

// DefaultLevel is the level of the lzip tool.
const DefaultLevel = 6

// levels is the table of the lzip manual: dictionary size and match length
// limit.
var levels = [10]struct {
	dictionary uint32
	length     int
}{
	{64 << 10, 16}, {1 << 20, 5}, {3 << 19, 6}, {2 << 20, 8}, {3 << 20, 12},
	{4 << 20, 20}, {8 << 20, 36}, {16 << 20, 68}, {24 << 20, 132}, {32 << 20, 273},
}

// WriterOption configures a Writer or Compress.
type WriterOption func(*writerConfig)

type writerConfig struct {
	dictionary uint32
	length     int
	memberSize int
	code       byte // of the dictionary
	lzma       []lzma.WriterOption
	preset     int
}

// WithDictionarySize sets how far back a match may reach, from
// MinDictionarySize to MaxDictionarySize, in place of the level's. A decoder
// needs as much memory. The header states the smallest size the format can that
// is at least n.
func WithDictionarySize(n uint32) WriterOption {
	return func(c *writerConfig) { c.dictionary = n }
}

// WithMatchLength sets the length, 5 to 273, from which a match is taken
// without looking for better, in place of the level's.
func WithMatchLength(n int) WriterOption {
	return func(c *writerConfig) { c.length = n }
}

// WithMemberSize cuts the data into members of n bytes, which are compressed on
// up to GOMAXPROCS goroutines and can be decompressed apart. The members do not
// refer to each other, so the output is larger; it depends on n but not on the
// number of goroutines. A writer holds a member, and its compressed form, for
// each goroutine. 0, the default, puts everything in one member.
//
// A member's dictionary is at most the member size, and at least
// MinDictionarySize: a match cannot reach past its member, so a larger one, the
// level's or WithDictionarySize's, is declared smaller.
func WithMemberSize(n int) WriterOption {
	return func(c *writerConfig) { c.memberSize = n }
}

func configureWriter(level int, opts []WriterOption) (writerConfig, error) {
	if level < 0 || level >= len(levels) {
		return writerConfig{}, core.Invalid(fmt.Errorf("lzip: level %d is not between 0 and 9", level))
	}
	c := writerConfig{dictionary: levels[level].dictionary, length: levels[level].length}
	for _, o := range opts {
		o(&c)
	}
	switch {
	case c.length < 5 || c.length > 273:
		return c, core.Invalid(fmt.Errorf("lzip: match length %d is not between 5 and 273", c.length))
	case c.memberSize < 0:
		return c, core.Invalid(fmt.Errorf("lzip: member size %d is negative", c.memberSize))
	case c.dictionary < MinDictionarySize || c.dictionary > MaxDictionarySize:
		_, err := DictionaryByte(c.dictionary)
		return c, err
	}
	if c.memberSize > 0 && uint64(c.memberSize) < uint64(c.dictionary) {
		// A member cannot use more of a dictionary than it is long.
		c.dictionary = max(uint32(c.memberSize), MinDictionarySize)
	}
	c.code, _ = DictionaryByte(c.dictionary) // in range
	// Level 0 is the fast encoder; the others plan ahead and search a tree.
	c.preset = lzma.DefaultPreset
	if level == 0 {
		c.preset = 0
	}
	c.lzma = []lzma.WriterOption{
		lzma.WithProperties(literalContextBits, literalPositionBits, positionBits),
		lzma.WithDictionarySize(c.dictionary),
		lzma.WithNiceLength(c.length),
		lzma.WithEndMarker(),
	}
	return c, nil
}

func (c *writerConfig) appendHeader(dst []byte) []byte {
	return append(append(dst, magic...), version, c.code)
}

// appendTrailer appends the trailer of a member whose LZMA stream is compressed
// bytes long.
func appendTrailer(dst []byte, crc uint32, length, compressed uint64) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, crc)
	dst = binary.LittleEndian.AppendUint64(dst, length)
	return binary.LittleEndian.AppendUint64(dst, headerSize+compressed+trailerSize)
}

// member appends a whole member holding data to dst.
func (c *writerConfig) member(dst, data []byte) ([]byte, error) {
	start := len(dst)
	out, _, err := lzma.CompressRaw(c.appendHeader(dst), data, c.preset, c.lzma...)
	if err != nil {
		return dst, err
	}
	compressed := len(out) - start - headerSize
	return appendTrailer(out, crc32.ChecksumIEEE(data), uint64(len(data)), uint64(compressed)), nil
}

// Compress appends src to dst as lzip data at a level from 0, the fastest, to 9
// and returns the extended slice. The output is what a Writer writes. On error
// it returns dst as it was passed. It is safe for concurrent use.
func Compress(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	c, err := configureWriter(level, opts)
	if err != nil {
		return dst, err
	}
	if c.memberSize == 0 || len(src) <= c.memberSize {
		out, err := c.member(dst, src)
		if err != nil {
			return dst, err
		}
		return out, nil
	}
	sink := appender(dst)
	z := &Writer{config: c}
	z.Reset(&sink)
	if _, err := z.Write(src); err != nil {
		return dst, err
	}
	if err := z.Close(); err != nil {
		return dst, err
	}
	return sink, nil
}

type appender []byte

func (a *appender) Write(p []byte) (int, error) {
	*a = append(*a, p...)
	return len(p), nil
}

type jobResult struct {
	member []byte
	err    error
}

// Writer compresses lzip data to an io.Writer. LZMA has no flush: output
// follows the input at a distance, and Close writes the rest. It is not safe for
// concurrent use.
type Writer struct {
	config  writerConfig
	out     stream.Output
	members int
	open    bool
	err     error

	// With one member for everything.
	lz       *lzma.Writer
	inMember bool
	payload  int64 // where the LZMA stream starts
	length   uint64
	crc      uint32

	// With a member size.
	job  []byte
	jobs []chan jobResult
}

// NewWriter returns a Writer at a level from 0, the fastest, to 9; DefaultLevel
// is 6. Close must be called.
func NewWriter(w io.Writer, level int, opts ...WriterOption) (*Writer, error) {
	c, err := configureWriter(level, opts)
	if err != nil {
		return nil, err
	}
	z := &Writer{config: c}
	z.Reset(w)
	return z, nil
}

// Reset starts over on w with the same level and options.
func (z *Writer) Reset(w io.Writer) {
	z.out = stream.Output{W: w}
	z.members, z.open, z.err = 0, true, nil
	z.inMember, z.length, z.crc = false, 0, 0
	z.job, z.jobs = z.job[:0], nil
}

func (z *Writer) emit(p []byte) {
	if z.err == nil {
		_, z.err = z.out.Write(p)
	}
}

// startMember writes the header of the one member and prepares its stream.
func (z *Writer) startMember() {
	z.inMember = true
	z.emit(z.config.appendHeader(nil))
	z.payload = z.out.Written
	if z.lz != nil {
		z.lz.Reset(&z.out)
		return
	}
	var err error
	if z.lz, err = lzma.NewRawWriter(&z.out, z.config.preset, z.config.lzma...); err != nil {
		z.err = err
	}
}

// startJob hands the gathered member to a goroutine, and writes finished
// members while more than the given number are under way.
func (z *Writer) startJob(under int) {
	if len(z.job) > 0 || z.members == 0 {
		z.members++
		result := make(chan jobResult, 1)
		go func(c writerConfig, data []byte) {
			m, err := c.member(nil, data)
			result <- jobResult{m, err}
		}(z.config, z.job)
		z.jobs = append(z.jobs, result)
		z.job = nil
	}
	for len(z.jobs) > under {
		r := <-z.jobs[0]
		z.jobs = z.jobs[1:]
		if r.err != nil && z.err == nil {
			z.err = r.err
		}
		z.emit(r.member)
	}
}

// Write implements io.Writer. It does not keep or modify p. An error is
// permanent until Reset.
func (z *Writer) Write(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	if len(p) == 0 || z.err != nil {
		return 0, z.err
	}
	if z.config.memberSize == 0 {
		if !z.inMember {
			z.startMember()
		}
		if z.err == nil {
			z.crc = crc32.Update(z.crc, crc32.IEEETable, p)
			z.length += uint64(len(p))
			_, z.err = z.lz.Write(p)
		}
		if z.err != nil {
			return 0, z.err
		}
		return len(p), nil
	}
	n := 0
	for n < len(p) && z.err == nil {
		k := min(len(p)-n, z.config.memberSize-len(z.job))
		z.job = append(z.job, p[n:n+k]...)
		n += k
		if len(z.job) == z.config.memberSize {
			z.startJob(runtime.GOMAXPROCS(0))
		}
	}
	return n, z.err
}

// Close writes what is left, a member of no data if nothing was written. It does
// not close the underlying writer. A Writer that has been closed stays closed
// until Reset.
func (z *Writer) Close() error {
	if !z.open {
		return z.err
	}
	z.open = false
	if z.err != nil {
		return z.err
	}
	if z.config.memberSize > 0 {
		z.startJob(0)
		return z.err
	}
	if !z.inMember {
		z.startMember()
	}
	if z.err == nil {
		z.err = z.lz.Close()
	}
	z.emit(appendTrailer(nil, z.crc, z.length, uint64(z.out.Written-z.payload)))
	return z.err
}
