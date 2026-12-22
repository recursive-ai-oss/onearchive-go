package xz

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"sync"

	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/lzmadec"
	"recursiveai.org/go/onearchive/lzma"
)

// ReaderOption configures a Reader or Decompress.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits      Limits
	trailing    bool
	unverified  bool
	unknownSums bool
}

// WithLimits sets the limits. The default is the zero Limits: a dictionary of at
// most 64 MiB and at most 1 GiB of output. In each field of Limits 0 means the
// default, not a limit of nothing, and Unlimited means no limit.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithTrailingData leaves what follows the last stream and its padding alone
// instead of rejecting it: a reader returns io.EOF there, and Buffered returns
// what it had already read beyond that point. Bytes that begin a stream are
// still read as one.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.trailing = true }
}

// WithoutVerification skips computing and comparing the checks of the blocks.
// The headers, the index and the footers are still verified.
func WithoutVerification() ReaderOption {
	return func(c *readerConfig) { c.unverified = true }
}

// WithUnsupportedChecks reads streams whose check is of a kind this package
// cannot compute, without verifying their data. By default they fail with
// ErrUnsupported.
func WithUnsupportedChecks() ReaderOption {
	return func(c *readerConfig) { c.unknownSums = true }
}

func configure(opts []ReaderOption) (c readerConfig) {
	for _, o := range opts {
		o(&c)
	}
	return c
}

// What a decoder expects next.
type state uint8

const (
	atStream   state = iota // a stream header
	atBlock                 // a block header or the index
	inBlock                 // compressed data
	afterBlock              // padding and check
	betweenStreams
)

type block struct {
	header       int
	start        int64 // input offset of the compressed data
	compressed   int64 // declared sizes; -1 if not
	uncompressed int64
	length       int64 // decoded so far
}

// decoder is what Reader and Decompress share.
type decoder struct {
	config  readerConfig
	in      lzmadec.Input
	lz      lzmadec.Decoder
	meter   core.Meter
	state   state
	check   Check
	block   block
	digest  digest
	blocks  uint64
	records hash.Hash // of the sizes of the blocks, to compare the index with
	chain   chain

	// buf holds filtered data: buf[:final] has been handed out, the rest waits
	// for more.
	buf   []byte
	final int

	whole bool // the output is out, not handed out piece by piece
	out   []byte
}

func (d *decoder) reset() {
	d.state, d.blocks, d.check = atStream, 0, CheckNone
	d.chain.reset()
	d.buf, d.final = d.buf[:0], 0
	if d.records == nil {
		d.records = sha256.New()
	}
	d.records.Reset()
	l := d.config.limits
	if l.MaxExpansionRatio == 0 {
		l.MaxExpansionRatio = Unlimited
	}
	d.meter = core.NewMeter(l, "xz", "")
}

func (d *decoder) invalid(expected string) error {
	return &FormatError{Format: "xz", Offset: d.in.Offset(), Expected: expected}
}

func (d *decoder) badCRC() error {
	return &ChecksumError{Format: "xz", Offset: d.in.Offset(), Checksum: "CRC-32"}
}

func unsupported(format string, args ...any) error {
	return &UnsupportedError{Format: "xz", Feature: fmt.Sprintf(format, args...)}
}

// need returns the next n bytes of input without using them. what names them.
func (d *decoder) need(n int, what string) ([]byte, error) {
	if !d.in.Fill(n) {
		if err := d.in.Err(); err != nil {
			return nil, err
		}
		return nil, &FormatError{Format: "xz", Offset: d.in.Offset() + int64(len(d.in.Bytes())),
			Expected: what, Err: io.ErrUnexpectedEOF}
	}
	return d.in.Bytes()[:n], nil
}

// readStreamHeader reads the header of 2.1.1.
func (d *decoder) readStreamHeader() error {
	b, err := d.need(headerSize, "a stream header")
	if err != nil {
		if d.in.Fill(len(magic)) && string(d.in.Bytes()[:len(magic)]) != magic {
			return d.invalid("the magic bytes of an xz stream")
		}
		return err
	}
	switch {
	case string(b[:6]) != magic:
		return d.invalid("the magic bytes of an xz stream")
	case crc32.ChecksumIEEE(b[6:8]) != binary.LittleEndian.Uint32(b[8:]):
		return d.badCRC()
	case b[6] != 0 || b[7] > 15:
		return unsupported("reserved stream flags %02x %02x", b[6], b[7])
	}
	d.check = Check(b[7])
	if !d.check.known() && !d.config.unknownSums {
		return unsupported("%v", d.check)
	}
	d.in.Advance(headerSize)
	d.blocks = 0
	d.records.Reset()
	d.state = atBlock
	return nil
}

// readBlockHeader reads the header of 3.1, whose first byte is buffered, and
// prepares for the data.
func (d *decoder) readBlockHeader() error {
	size := (int(d.in.Bytes()[0]) + 1) * 4
	b, err := d.need(size, "a block header")
	if err != nil {
		return err
	}
	if crc32.ChecksumIEEE(b[:size-4]) != binary.LittleEndian.Uint32(b[size-4:]) {
		return d.badCRC()
	}
	flags := b[1]
	if flags&0x3C != 0 {
		return unsupported("reserved block flags %02x", flags)
	}
	rest := b[2 : size-4]
	vli := func() (uint64, bool) {
		v, n := readVLI(rest)
		rest = rest[n:]
		return v, n > 0
	}
	d.block = block{header: size, compressed: -1, uncompressed: -1}
	if flags&0x40 != 0 {
		v, ok := vli()
		if !ok || v == 0 || v > math.MaxInt64-2048 {
			return d.invalid("a compressed size")
		}
		d.block.compressed = int64(v)
	}
	if flags&0x80 != 0 {
		v, ok := vli()
		if !ok {
			return d.invalid("an uncompressed size")
		}
		d.block.uncompressed = int64(v)
	}
	d.chain.reset()
	var dictionary uint32
	count := int(flags&3) + 1
	for i := range count {
		id, ok := vli()
		length, ok2 := vli()
		if !ok || !ok2 || id >= 1<<62 || length > uint64(len(rest)) {
			return d.invalid("filter flags")
		}
		props := rest[:length]
		rest = rest[length:]
		last := i == count-1
		var f Filter
		switch {
		case id == lzma2ID:
			if !last {
				return d.invalid("LZMA2 as the last filter only")
			}
			if len(props) != 1 {
				return d.invalid("one byte of LZMA2 properties")
			}
			if dictionary, err = lzma.DictionarySize(props[0]); err != nil {
				return unsupported("LZMA2 properties %02x", props[0])
			}
			continue
		case id == deltaID:
			if len(props) != 1 {
				return d.invalid("one byte of Delta properties")
			}
			f.Distance = int(props[0]) + 1
		case id >= uint64(filter.X86) && id <= uint64(filter.RISCV):
			f.Arch = filter.Arch(id)
			switch len(props) {
			case 0:
			case 4:
				f.StartOffset = binary.LittleEndian.Uint32(props)
			default:
				return d.invalid("0 or 4 bytes of branch filter properties")
			}
		default:
			return unsupported("filter %#x", id)
		}
		if last {
			return d.invalid("LZMA2 as the last filter")
		}
		converter, err := f.converter(false)
		if err != nil {
			return d.invalid("an aligned start offset")
		}
		// Decoding undoes the last filter first.
		d.chain.converters = append(d.chain.converters, nil)
		copy(d.chain.converters[1:], d.chain.converters)
		d.chain.converters[0] = converter
	}
	for _, c := range rest {
		if c != 0 {
			return unsupported("data in the header padding")
		}
	}

	l := d.config.limits
	if err := core.CheckWindow(l, "xz", uint64(dictionary), lzma.DefaultMaxDictionarySize); err != nil {
		return err
	}
	window := uint64(dictionary)
	if u := d.block.uncompressed; u >= 0 {
		if u > d.meter.Room() {
			return &LimitError{Format: "xz", Limit: "MaxTotalSize", Max: d.meter.Room(), Value: u}
		}
		window = min(window, uint64(u))
	}
	// The window and the literal tables of lc + lp = 4.
	if err := core.CheckMemory(l, "xz", window+2*0x300<<4, Unlimited); err != nil {
		return err
	}
	d.in.Advance(size)
	d.block.start = d.in.Offset()
	d.digest.reset(d.verified())
	d.lz.StartLZMA2(&d.in, &d.meter, "xz", dictionary)
	d.buf, d.final = d.buf[:0], 0
	d.state = inBlock
	return nil
}

func (d *decoder) verified() Check {
	if d.config.unverified || !d.check.known() {
		return CheckNone
	}
	return d.check
}

// deliver accounts for data in its final form.
func (d *decoder) deliver(p []byte) error {
	d.block.length += int64(len(p))
	if u := d.block.uncompressed; u >= 0 && d.block.length > u {
		return d.invalid("no more data than the block header declares")
	}
	d.digest.write(p)
	return nil
}

// data decodes more of the block and returns it, possibly nothing. The result is
// valid until the next call.
func (d *decoder) data() ([]byte, error) {
	d.buf = d.buf[:copy(d.buf, d.buf[d.final:])]
	d.chain.drop(d.final)
	d.final = 0
	p, err := d.lz.Next()
	end := err == io.EOF
	if err != nil && !end {
		return nil, err
	}
	if len(d.chain.converters) > 0 {
		d.buf = append(d.buf, p...)
		d.final = d.chain.convert(d.buf, end)
		p = d.buf[:d.final]
	}
	if err := d.deliver(p); err != nil {
		return nil, err
	}
	if end {
		d.state = afterBlock
	}
	return p, nil
}

// wholeData appends all of the block to d.out, which then serves as the window.
func (d *decoder) wholeData(inputSize int) error {
	from := len(d.out)
	d.lz.SetOutput(d.out, inputSize)
	produced := int64(0)
	for {
		p, err := d.lz.Next()
		produced += int64(len(p))
		if u := d.block.uncompressed; u >= 0 && produced > u {
			return d.invalid("no more data than the block header declares")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	d.out = d.lz.Output()
	d.chain.convert(d.out[from:], true)
	d.state = afterBlock
	return d.deliver(d.out[from:])
}

// endBlock reads what follows the data of a block (3.3, 3.4).
func (d *decoder) endBlock() error {
	b := &d.block
	compressed := d.in.Offset() - b.start
	switch {
	case b.compressed >= 0 && compressed != b.compressed:
		return d.invalid("the compressed size that the block header declares")
	case b.uncompressed >= 0 && b.length != b.uncompressed:
		return d.invalid("the uncompressed size that the block header declares")
	}
	padding := int(-compressed & 3)
	size := padding + d.check.Size()
	p, err := d.need(size, "block padding and check")
	if err != nil {
		return err
	}
	for _, c := range p[:padding] {
		if c != 0 {
			return d.invalid("null bytes of block padding")
		}
	}
	if d.verified() != CheckNone {
		var sum [32]byte
		if !bytes.Equal(d.digest.sum(sum[:0]), p[padding:]) {
			return &ChecksumError{Format: "xz", Offset: d.in.Offset() + int64(padding), Checksum: d.check.String()}
		}
	}
	d.in.Advance(size)
	d.blocks++
	var r [16]byte
	binary.LittleEndian.PutUint64(r[:], uint64(int64(b.header)+compressed+int64(d.check.Size())))
	binary.LittleEndian.PutUint64(r[8:], uint64(b.length))
	d.records.Write(r[:])
	d.state = atBlock
	return nil
}

// readIndex reads the index (4) and the stream footer (2.1.2), whose first byte
// is buffered.
func (d *decoder) readIndex() error {
	var crc uint32
	start := d.in.Offset()
	use := func(n int) {
		crc = crc32.Update(crc, crc32.IEEETable, d.in.Bytes()[:n])
		d.in.Advance(n)
	}
	vli := func() (uint64, error) {
		for n := 1; ; n++ {
			p, err := d.need(n, "an index")
			if err != nil {
				return 0, err
			}
			if p[n-1] < 0x80 || n == 9 {
				v, used := readVLI(p)
				if used == 0 {
					return 0, d.invalid("a multibyte integer")
				}
				use(used)
				return v, nil
			}
		}
	}
	use(1) // the indicator
	count, err := vli()
	if err != nil {
		return err
	}
	if count != d.blocks {
		return d.invalid(fmt.Sprintf("an index of %d blocks", d.blocks))
	}
	listed := sha256.New()
	for range count {
		var r [16]byte
		for i := 0; i < 16; i += 8 {
			v, err := vli()
			if err != nil {
				return err
			}
			binary.LittleEndian.PutUint64(r[i:], v)
		}
		listed.Write(r[:])
	}
	var a, b [sha256.Size]byte
	if !bytes.Equal(listed.Sum(a[:0]), d.records.Sum(b[:0])) {
		return d.invalid("an index that matches the blocks")
	}
	padding := int(-(d.in.Offset() - start) & 3)
	p, err := d.need(padding+4, "index padding and CRC-32")
	if err != nil {
		return err
	}
	for _, c := range p[:padding] {
		if c != 0 {
			return d.invalid("null bytes of index padding")
		}
	}
	use(padding)
	if binary.LittleEndian.Uint32(d.in.Bytes()) != crc {
		return d.badCRC()
	}
	d.in.Advance(4)
	size := d.in.Offset() - start

	f, err := d.need(headerSize, "a stream footer")
	if err != nil {
		return err
	}
	switch {
	case string(f[10:]) != footer:
		return d.invalid("the magic bytes of a stream footer")
	case crc32.ChecksumIEEE(f[4:10]) != binary.LittleEndian.Uint32(f):
		return d.badCRC()
	case (int64(binary.LittleEndian.Uint32(f[4:]))+1)*4 != size:
		return d.invalid("the size of the index as backward size")
	case f[8] != 0 || Check(f[9]) != d.check:
		return d.invalid("the flags of the stream header")
	}
	d.in.Advance(headerSize)
	d.state = betweenStreams
	return nil
}

// nextStream skips stream padding (2.2) and returns io.EOF at the end.
func (d *decoder) nextStream() error {
	for d.in.Fill(4) && binary.LittleEndian.Uint32(d.in.Bytes()) == 0 {
		d.in.Advance(4)
	}
	if d.in.Fill(len(magic)) && string(d.in.Bytes()[:len(magic)]) == magic {
		d.state = atStream
		return nil
	}
	if err := d.in.Err(); err != nil {
		return err
	}
	if len(d.in.Bytes()) > 0 && !d.config.trailing {
		return d.invalid("another stream, padding in fours or the end of the input")
	}
	return io.EOF
}

// step advances by one element of the format, returning decoded data if the
// element is compressed data.
func (d *decoder) step() ([]byte, error) {
	switch d.state {
	case atStream:
		return nil, d.readStreamHeader()
	case atBlock:
		b, err := d.need(1, "a block or the index")
		if err != nil {
			return nil, err
		}
		if b[0] == 0 {
			return nil, d.readIndex()
		}
		return nil, d.readBlockHeader()
	case inBlock:
		if d.whole {
			return nil, d.wholeData(len(d.in.Bytes()))
		}
		return d.data()
	case afterBlock:
		return nil, d.endBlock()
	}
	return nil, d.nextStream()
}

// Reader decompresses .xz data from an io.Reader: all of its streams, with the
// padding between them. It reads ahead, and returns what it has decoded before
// waiting for more input. Data is handed out before the check of its block has
// been compared, so only reading to io.EOF shows that it is sound. It is not
// safe for concurrent use.
//
// By default bytes after the last stream that are no stream padding are an
// error.
//
// The zero Reader can be used after Reset. Before that, and after Close,
// reading fails with fs.ErrClosed.
type Reader struct {
	d       decoder
	pending []byte
	open    bool
	err     error
}

// NewReader returns a Reader of r. Nothing is read until the first use.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{d: decoder{config: configure(opts)}}
	z.Reset(r)
	return z
}

// Reset starts over on r, with the same options.
func (z *Reader) Reset(r io.Reader) {
	z.d.in.Reset(r)
	z.d.reset()
	z.pending, z.open, z.err = nil, true, nil
}

func (z *Reader) next() { z.pending, z.err = z.d.step() }

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF. An error is permanent until
// Reset.
func (z *Reader) Read(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	for len(z.pending) == 0 {
		if z.err != nil {
			return 0, z.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		z.next()
	}
	n := copy(p, z.pending)
	z.pending = z.pending[n:]
	return n, nil
}

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (z *Reader) WriteTo(w io.Writer) (total int64, err error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	for {
		if len(z.pending) > 0 {
			n, err := w.Write(z.pending)
			total += int64(n)
			z.pending = z.pending[n:]
			if err == nil && len(z.pending) > 0 {
				err = io.ErrShortWrite
			}
			if err != nil {
				return total, err
			}
			continue
		}
		if z.err == io.EOF {
			return total, nil
		}
		if z.err != nil {
			return total, z.err
		}
		z.next()
	}
}

// Check returns the kind of check of the stream being read, reading its header
// if nothing has yet.
func (z *Reader) Check() (Check, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	if z.d.state == atStream && z.err == nil && len(z.pending) == 0 {
		z.next()
	}
	if z.d.state == atStream && z.err != nil {
		return 0, z.err
	}
	return z.d.check, nil
}

// InputOffset returns the number of compressed bytes used since Reset.
func (z *Reader) InputOffset() int64 { return z.d.in.Offset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method.
func (z *Reader) Buffered() []byte {
	if !z.open {
		return nil
	}
	return z.d.in.Bytes()
}

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the reader usable again. It does not close the underlying reader.
func (z *Reader) Close() error {
	err := z.err
	z.d = decoder{config: z.d.config}
	z.pending, z.open = nil, false
	if err == io.EOF {
		return nil
	}
	return err
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

// Decompress appends the content of the .xz data src to dst and returns the
// extended slice. On error it returns dst as it was passed. It is safe for
// concurrent use.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	d := decoders.Get().(*decoder)
	defer func() {
		d.in.Release()
		d.lz.Release()
		d.out, d.config = nil, readerConfig{}
		decoders.Put(d)
	}()
	d.config, d.whole, d.out = configure(opts), true, dst
	d.reset()
	d.in.ResetBytes(src)
	for {
		if _, err := d.step(); err != nil {
			if err == io.EOF {
				return d.out, nil
			}
			return dst, err
		}
	}
}
