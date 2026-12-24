package lzip

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"io/fs"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/lzmadec"
	"recursiveai.org/go/onearchive/internal/pull"
	"recursiveai.org/go/onearchive/lzma"
)

// ReaderOption configures a Reader or Decompress.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits     Limits
	trailing   bool
	unverified bool
}

// WithLimits sets the limits. The default is the zero Limits: a dictionary of at
// most 64 MiB and at most 1 GiB of output. In each field of Limits 0 means the
// default, not a limit of nothing, and Unlimited means no limit.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithTrailingData leaves what follows the last member alone instead of
// rejecting it: a reader returns io.EOF there, and Buffered returns what it had
// already read beyond that point. Bytes that begin with the magic bytes are
// still read as a member.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.trailing = true }
}

// WithoutChecksum skips computing and comparing the CRC-32 of the data. The
// sizes in the trailer of each member are still verified.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.unverified = true }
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
	atHeader state = iota // of the first member
	inMember
	atTrailer
	betweenMembers
)

// decoder is what Reader and Decompress share.
type decoder struct {
	config readerConfig
	in     lzmadec.Input
	lz     lzmadec.Decoder
	meter  core.Meter
	state  state
	start  int64 // input offset of the member
	length uint64
	crc    uint32

	whole bool // the output is out, not handed out piece by piece
	out   []byte
}

func (d *decoder) reset() {
	d.state = atHeader
	l := d.config.limits
	if l.MaxExpansionRatio == 0 {
		l.MaxExpansionRatio = Unlimited
	}
	d.meter = core.NewMeter(l, "lzip", "")
}

func (d *decoder) invalid(expected string) error {
	return &FormatError{Format: "lzip", Offset: d.in.Offset(), Expected: expected}
}

// need returns the next n bytes of input without using them. what names them.
func (d *decoder) need(n int, what string) ([]byte, error) {
	if !d.in.Fill(n) {
		if err := d.in.Err(); err != nil {
			return nil, err
		}
		return nil, &FormatError{Format: "lzip", Offset: d.in.Offset() + int64(len(d.in.Bytes())),
			Expected: what, Err: io.ErrUnexpectedEOF}
	}
	return d.in.Bytes()[:n], nil
}

func (d *decoder) readHeader() error {
	b, err := d.need(headerSize, "a member header")
	if err != nil {
		if d.in.Fill(len(magic)) && string(d.in.Bytes()[:len(magic)]) != magic {
			return d.invalid("the magic bytes LZIP")
		}
		return err
	}
	if string(b[:4]) != magic {
		return d.invalid("the magic bytes LZIP")
	}
	if b[4] != version {
		return &UnsupportedError{Format: "lzip", Feature: "member version other than 1"}
	}
	dictionary, err := DictionarySize(b[5])
	if err != nil {
		return d.invalid("a dictionary size from 4 KiB to 512 MiB")
	}
	l := d.config.limits
	if err := core.CheckWindow(l, "lzip", uint64(dictionary), lzma.DefaultMaxDictionarySize); err != nil {
		return err
	}
	const literals = 0x300 << (literalContextBits + literalPositionBits)
	if err := core.CheckMemory(l, "lzip", uint64(dictionary)+2*literals, Unlimited); err != nil {
		return err
	}
	d.start = d.in.Offset()
	d.in.Advance(headerSize)
	d.length, d.crc = 0, 0
	d.lz.StartLZMA(&d.in, &d.meter, "lzip", literalContextBits, literalPositionBits, positionBits, dictionary, -1)
	d.state = inMember
	return nil
}

// deliver accounts for decoded data.
func (d *decoder) deliver(p []byte) {
	d.length += uint64(len(p))
	if !d.config.unverified {
		d.crc = crc32.Update(d.crc, crc32.IEEETable, p)
	}
}

func (d *decoder) data() ([]byte, error) {
	if d.whole {
		from := len(d.out)
		d.lz.SetOutput(d.out, len(d.in.Bytes()))
		for {
			if _, err := d.lz.Next(); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
		}
		d.out = d.lz.Output()
		d.deliver(d.out[from:])
		d.state = atTrailer
		return nil, nil
	}
	p, err := d.lz.Next()
	if err == io.EOF {
		d.state, err = atTrailer, nil
	}
	if err != nil {
		return nil, err
	}
	d.deliver(p)
	return p, nil
}

func (d *decoder) readTrailer() error {
	b, err := d.need(trailerSize, "a member trailer")
	if err != nil {
		return err
	}
	// The sizes come first: a stream that ends early leaves them out of place,
	// which is not a failure of the data.
	switch {
	case binary.LittleEndian.Uint64(b[4:]) != d.length:
		return d.invalid("the data size of the member")
	case binary.LittleEndian.Uint64(b[12:]) != uint64(d.in.Offset()-d.start+trailerSize):
		return d.invalid("the size of the member")
	case !d.config.unverified && binary.LittleEndian.Uint32(b) != d.crc:
		return &ChecksumError{Format: "lzip", Offset: d.in.Offset(), Checksum: "CRC-32"}
	}
	d.in.Advance(trailerSize)
	d.state = betweenMembers
	return nil
}

func (d *decoder) nextMember() error {
	if d.in.Fill(len(magic)) && string(d.in.Bytes()[:len(magic)]) == magic {
		return d.readHeader()
	}
	if err := d.in.Err(); err != nil {
		return err
	}
	if len(d.in.Bytes()) > 0 && !d.config.trailing {
		return d.invalid("another member or the end of the input")
	}
	return io.EOF
}

// step advances by one element of the format, returning decoded data if the
// element is compressed data.
func (d *decoder) step() ([]byte, error) {
	switch d.state {
	case atHeader:
		return nil, d.readHeader()
	case inMember:
		return d.data()
	case atTrailer:
		return nil, d.readTrailer()
	}
	return nil, d.nextMember()
}

// Reader decompresses lzip data from an io.Reader: all of its members. It reads
// ahead, and returns what it has decoded before waiting for more input. Data is
// handed out before the trailer of its member has been compared, so only reading
// to io.EOF shows that it is sound. It is not safe for concurrent use.
//
// By default bytes after the last member are an error.
//
// The zero Reader can be used after Reset. Before that, and after Close,
// reading fails with fs.ErrClosed.
type Reader struct {
	p     pull.Reader
	d     decoder
	guard core.Guard
}

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF. An error is permanent until
// Reset.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.p.Read(p)
}

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (z *Reader) WriteTo(w io.Writer) (int64, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.p.WriteTo(w)
}

// NewReader returns a Reader of r. Nothing is read until the first use.
//
// Output is limited to 1 GiB in all, and reading past that is a LimitError;
// WithLimits changes it, with Unlimited for none.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{d: decoder{config: configure(opts)}}
	z.Reset(r)
	return z
}

// Reset starts over on r, with the same options.
func (z *Reader) Reset(r io.Reader) {
	z.d.in.Reset(r)
	z.d.reset()
	z.p.Reset(z.d.step)
	z.guard.Reopen()
}

// InputOffset returns the number of compressed bytes used since Reset.
func (z *Reader) InputOffset() int64 { return z.d.in.Offset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method.
func (z *Reader) Buffered() []byte {
	if !z.p.Open() {
		return nil
	}
	return z.d.in.Bytes()
}

// leave ends a call that Enter began.
func (z *Reader) leave() {
	if z.guard.Leave() {
		_ = z.close()
		z.guard.Released()
	}
}

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the reader usable again. It does not close the underlying reader.
func (z *Reader) Close() error {
	if !z.guard.Close() {
		return nil
	}
	defer z.guard.Released()
	return z.close()
}

func (z *Reader) close() error {
	err := z.p.Close()
	z.d = decoder{config: z.d.config}
	return err
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

// Decompress appends the content of the lzip data src to dst and returns the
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
