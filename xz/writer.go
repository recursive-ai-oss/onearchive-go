package xz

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

// minBlockDictionary is the smallest dictionary of LZMA.
const minBlockDictionary = 4096

// WriterOption configures a Writer or Compress.
type WriterOption func(*writerConfig)

type writerConfig struct {
	check     Check
	blockSize int
	filters   []Filter
	lzma      []lzma.WriterOption

	preset     int
	dictionary uint32
}

// WithCheck sets the integrity check; the default is CheckCRC64.
func WithCheck(c Check) WriterOption {
	return func(w *writerConfig) { w.check = c }
}

// WithBlockSize cuts the data into blocks of n bytes, which are compressed on
// up to GOMAXPROCS goroutines and can be decompressed apart. The blocks do not
// refer to each other, so the output is larger; it depends on n but not on the
// number of goroutines. A writer holds a block, and its compressed form, for
// each goroutine. 0, the default, puts everything in one block.
//
// A block's dictionary is at most the block size, and at least 4096: a match
// cannot reach past its block, so a larger one is declared smaller. Blocks take
// the place of lzma.WithJobSize, and setting both is refused.
func WithBlockSize(n int) WriterOption {
	return func(w *writerConfig) { w.blockSize = n }
}

// WithFilters sets the transforms applied to the data before LZMA2, in order,
// at most three. There are none by default.
func WithFilters(f ...Filter) WriterOption {
	return func(w *writerConfig) { w.filters = append([]Filter(nil), f...) }
}

// WithLZMA sets options of the LZMA2 compression, such as lzma.WithExtreme or
// lzma.WithDictionarySize.
func WithLZMA(opts ...lzma.WriterOption) WriterOption {
	return func(w *writerConfig) { w.lzma = append(w.lzma, opts...) }
}

func configureWriter(preset int, opts []WriterOption) (writerConfig, error) {
	c := writerConfig{check: CheckCRC64, preset: preset}
	for _, o := range opts {
		o(&c)
	}
	s, err := lzma.ResolveSettings(preset, c.lzma...)
	switch {
	case err != nil:
		return c, err
	case s.LC+s.LP > 4:
		return c, core.Invalid(fmt.Errorf("xz: lc %d + lp %d is over 4", s.LC, s.LP))
	case !c.check.known():
		return c, core.Invalid(fmt.Errorf("xz: %v cannot be computed", c.check))
	case c.blockSize < 0:
		return c, core.Invalid(fmt.Errorf("xz: block size %d is negative", c.blockSize))
	case c.blockSize > 0 && s.JobSize > 0:
		// Blocks are the jobs: a job size would be dropped.
		return c, fmt.Errorf("xz: WithBlockSize and lzma.WithJobSize are both set: %w", fs.ErrInvalid)
	case len(c.filters) >= MaxFilters:
		return c, core.Invalid(fmt.Errorf("xz: %d filters before LZMA2, at most %d fit", len(c.filters), MaxFilters-1))
	}
	for _, f := range c.filters {
		if _, err := f.converter(true); err != nil {
			return c, err
		}
	}
	c.dictionary = s.DictionarySize
	if c.blockSize > 0 && uint64(c.blockSize) < uint64(c.dictionary) {
		// A block cannot use more of a dictionary than it is long.
		c.dictionary = max(uint32(c.blockSize), minBlockDictionary)
		c.lzma = append(c.lzma, lzma.WithDictionarySize(c.dictionary))
	}
	return c, nil
}

func (c *writerConfig) newChain() (ch chain) {
	for _, f := range c.filters {
		conv, _ := f.converter(true) // checked by configureWriter
		ch.converters = append(ch.converters, conv)
	}
	return ch
}

func appendStreamHeader(dst []byte, c Check) []byte {
	dst = append(dst, magic...)
	dst = append(dst, 0, byte(c))
	return appendCRC32(dst, len(dst)-2)
}

// appendBlockHeader appends a block header (3.1). A size below 0 is left out.
func (c *writerConfig) appendBlockHeader(dst []byte, compressed, uncompressed int64) []byte {
	from := len(dst)
	dst = append(dst, 0, byte(len(c.filters)))
	if compressed >= 0 {
		dst[from+1] |= 0x40
		dst = appendVLI(dst, uint64(compressed))
	}
	if uncompressed >= 0 {
		dst[from+1] |= 0x80
		dst = appendVLI(dst, uint64(uncompressed))
	}
	for _, f := range c.filters {
		dst = f.appendFlags(dst)
	}
	dst = append(dst, lzma2ID, 1, lzma.DictionaryProperty(c.dictionary))
	for (len(dst)-from)%4 != 0 {
		dst = append(dst, 0)
	}
	dst[from] = byte((len(dst) - from) / 4) // (size with the CRC-32)/4 - 1
	return appendCRC32(dst, from)
}

// record is what the index says of a block (4.3).
type record struct{ unpadded, uncompressed uint64 }

// appendTrailer appends the index (4) and the stream footer (2.1.2).
func appendTrailer(dst []byte, c Check, records []record) []byte {
	from := len(dst)
	dst = appendVLI(append(dst, 0), uint64(len(records)))
	for _, r := range records {
		dst = appendVLI(appendVLI(dst, r.unpadded), r.uncompressed)
	}
	for (len(dst)-from)%4 != 0 {
		dst = append(dst, 0)
	}
	dst = appendCRC32(dst, from)
	var tail [6]byte // backward size and stream flags
	binary.LittleEndian.PutUint32(tail[:], uint32((len(dst)-from)/4-1))
	tail[5] = byte(c)
	dst = binary.LittleEndian.AppendUint32(dst, crc32.ChecksumIEEE(tail[:]))
	return append(append(dst, tail[:]...), footer...)
}

// block appends a whole block holding data to dst. With sizes, its header
// records them, which needs the compressed data first.
func (c *writerConfig) block(dst, data []byte, sizes bool) ([]byte, record, error) {
	var d digest
	d.reset(c.check)
	d.write(data)
	if len(c.filters) > 0 {
		filtered := append([]byte(nil), data...)
		ch := c.newChain()
		ch.convert(filtered, true)
		data = filtered
	}
	start := len(dst)
	var payload []byte
	var err error
	var header, compressed int
	if sizes {
		if payload, _, err = lzma.CompressLZMA2(nil, data, c.preset, c.lzma...); err == nil {
			dst = c.appendBlockHeader(dst, int64(len(payload)), int64(len(data)))
			header, compressed = len(dst)-start, len(payload)
			dst = append(dst, payload...)
		}
	} else {
		dst = c.appendBlockHeader(dst, -1, -1)
		header = len(dst) - start
		dst, _, err = lzma.CompressLZMA2(dst, data, c.preset, c.lzma...)
		compressed = len(dst) - start - header
	}
	if err != nil {
		return dst[:start], record{}, err
	}
	for n := compressed; n%4 != 0; n++ {
		dst = append(dst, 0)
	}
	dst = d.sum(dst)
	return dst, record{uint64(header + compressed + c.check.Size()), uint64(len(data))}, nil
}

// Compress appends src to dst as one .xz stream at a preset from 0, the
// fastest, to 9, and returns the extended slice. The output is what a Writer
// writes without flushes. On error it returns dst as it was passed. It is safe
// for concurrent use.
func Compress(dst, src []byte, preset int, opts ...WriterOption) ([]byte, error) {
	c, err := configureWriter(preset, opts)
	if err != nil {
		return dst, err
	}
	if c.blockSize > 0 {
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
	out := appendStreamHeader(dst, c.check)
	var records []record
	if len(src) > 0 {
		var r record
		if out, r, err = c.block(out, src, false); err != nil {
			return dst, err
		}
		records = append(records, r)
	}
	return appendTrailer(out, c.check, records), nil
}

type appender []byte

func (a *appender) Write(p []byte) (int, error) {
	*a = append(*a, p...)
	return len(p), nil
}

type jobResult struct {
	block  []byte
	record record
	err    error
}

// Writer compresses one .xz stream to an io.Writer. It is not safe for
// concurrent use.
type Writer struct {
	config  writerConfig
	out     stream.Output
	records []record
	started bool // the stream header is written
	open    bool
	err     error

	// With one block for everything.
	lz      *lzma.LZMA2Writer
	inBlock bool
	payload int64 // where the block's compressed data starts
	header  int
	length  uint64
	digest  digest
	chain   chain
	buf     []byte // data not yet final for the chain
	n       int

	// With a block size.
	job  []byte
	jobs []chan jobResult
}

// DefaultPreset is the preset of the xz tool, lzma.DefaultPreset.
const DefaultPreset = lzma.DefaultPreset

// NewWriter returns a Writer of a stream at a preset from 0, the fastest, to 9;
// DefaultPreset is 6. Close must be called.
func NewWriter(w io.Writer, preset int, opts ...WriterOption) (*Writer, error) {
	c, err := configureWriter(preset, opts)
	if err != nil {
		return nil, err
	}
	z := &Writer{config: c}
	z.Reset(w)
	return z, nil
}

// Reset starts a new stream on w with the same preset and options.
func (z *Writer) Reset(w io.Writer) {
	z.out = stream.Output{W: w}
	z.records, z.started, z.open, z.err = z.records[:0], false, true, nil
	z.inBlock, z.length, z.n = false, 0, 0
	z.job, z.jobs = z.job[:0], nil
}

func (z *Writer) emit(p []byte) {
	if z.err == nil {
		_, z.err = z.out.Write(p)
	}
}

func (z *Writer) start() {
	if !z.started {
		z.started = true
		z.emit(appendStreamHeader(nil, z.config.check))
	}
}

func (z *Writer) startBlock() {
	c := &z.config
	z.inBlock = true
	h := c.appendBlockHeader(nil, -1, -1)
	z.header = len(h)
	z.emit(h)
	z.payload = z.out.Written
	z.digest.reset(c.check)
	z.chain = c.newChain()
	if z.lz == nil {
		var err error
		if z.lz, err = lzma.NewLZMA2Writer(&z.out, c.preset, c.lzma...); err != nil {
			z.err = err
		}
	} else {
		z.lz.Reset(&z.out)
	}
}

func (z *Writer) compress(p []byte) {
	if len(p) > 0 && z.err == nil {
		_, z.err = z.lz.Write(p)
	}
}

// feed adds data to the one block.
func (z *Writer) feed(p []byte) {
	if !z.inBlock {
		z.startBlock()
	}
	if z.err != nil {
		return
	}
	z.digest.write(p)
	z.length += uint64(len(p))
	if len(z.chain.converters) == 0 {
		z.compress(p)
		return
	}
	if z.buf == nil {
		z.buf = make([]byte, 32<<10)
	}
	for len(p) > 0 && z.err == nil {
		k := copy(z.buf[z.n:], p)
		p = p[k:]
		z.n += k
		done := z.chain.convert(z.buf[:z.n], false)
		z.compress(z.buf[:done])
		z.n = copy(z.buf, z.buf[done:z.n])
		z.chain.drop(done)
	}
}

// startJob hands the gathered block to a goroutine, and writes finished blocks
// while more than the given number are under way.
func (z *Writer) startJob(under int) {
	if len(z.job) > 0 {
		result := make(chan jobResult, 1)
		go func(c writerConfig, data []byte) {
			b, r, err := c.block(nil, data, true)
			result <- jobResult{b, r, err}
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
		z.emit(r.block)
		z.records = append(z.records, r.record)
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
	z.start()
	if z.config.blockSize == 0 {
		z.feed(p)
		if z.err != nil {
			return 0, z.err
		}
		return len(p), nil
	}
	n := 0
	for n < len(p) && z.err == nil {
		k := min(len(p)-n, z.config.blockSize-len(z.job))
		z.job = append(z.job, p[n:n+k]...)
		n += k
		if len(z.job) == z.config.blockSize {
			z.startJob(runtime.GOMAXPROCS(0))
		}
	}
	return n, z.err
}

// Flush writes what has been written so far in a form a decoder can decode at
// once, at some cost in compression; where it falls is part of the output. With
// a block size it ends the current block. Behind a branch converter the last
// few bytes may only follow with more data. It does not flush the underlying
// writer.
func (z *Writer) Flush() error {
	if !z.open {
		return fs.ErrClosed
	}
	if z.err != nil {
		return z.err
	}
	z.start()
	if z.config.blockSize > 0 {
		z.startJob(0)
	} else if z.inBlock && z.err == nil {
		z.err = z.lz.Flush()
	}
	return z.err
}

// Close ends the stream: the last block, the index and the footer. It does not
// close the underlying writer. A Writer that has been closed stays closed until
// Reset.
func (z *Writer) Close() error {
	if !z.open {
		return z.err
	}
	z.open = false
	if z.err != nil {
		return z.err
	}
	z.start()
	switch {
	case z.config.blockSize > 0:
		z.startJob(0)
	case z.inBlock:
		z.chain.convert(z.buf[:z.n], true)
		z.compress(z.buf[:z.n])
		if z.err == nil {
			z.err = z.lz.Close()
		}
		compressed := z.out.Written - z.payload
		var b []byte
		for n := compressed; n%4 != 0; n++ {
			b = append(b, 0)
		}
		z.emit(z.digest.sum(b))
		z.records = append(z.records,
			record{uint64(z.header) + uint64(compressed) + uint64(z.config.check.Size()), z.length})
	}
	z.emit(appendTrailer(nil, z.config.check, z.records))
	return z.err
}
