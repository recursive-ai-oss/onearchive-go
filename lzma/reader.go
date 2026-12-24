package lzma

import (
	"encoding/binary"
	"io"
	"io/fs"
	"math"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/lzmadec"
)

// ReaderOption configures a reader or a decompression function.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits   Limits
	trailing bool
}

// WithLimits sets the limits. The default is the zero Limits: a dictionary of at
// most 64 MiB and at most 1 GiB of output. In each field of Limits 0 means the
// default, not a limit of nothing, and Unlimited means no limit.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithTrailingData leaves the bytes after the data alone instead of rejecting
// them: a reader returns io.EOF at the end of the data, and Buffered returns
// what it had already read beyond it.
func WithTrailingData() ReaderOption {
	return func(c *readerConfig) { c.trailing = true }
}

func configure(opts []ReaderOption) (c readerConfig) {
	for _, o := range opts {
		o(&c)
	}
	return c
}

const headerSize = PropertiesSize + 8

type kind uint8

const (
	kindFile kind = iota // .lzma
	kindRaw
	kindLZMA2
)

// stream is what the readers and the one-call functions share.
type stream struct {
	config readerConfig
	kind   kind
	props  Properties // of a raw stream, or read from the header
	size   int64      // declared uncompressed size; -1 if there is none
	dict   uint32     // of LZMA2

	in      lzmadec.Input
	dec     lzmadec.Decoder
	meter   core.Meter
	started bool
	open    bool   // Reset has been called and Close has not since
	header  bool   // props and size come from a .lzma header that was read
	pending []byte // decoded and not yet read
	err     error
	guard   core.Guard
}

func (s *stream) reset(r io.Reader) {
	s.guard.Reopen()
	s.in.Reset(r)
	s.started, s.open, s.header, s.pending, s.err = false, true, false, nil, nil
}

func (s *stream) format() string {
	if s.kind == kindLZMA2 {
		return "lzma2"
	}
	return "lzma"
}

func (s *stream) readHeader() error {
	if !s.in.Fill(headerSize) {
		if err := s.in.Err(); err != nil {
			return err
		}
		return &FormatError{Format: "lzma", Offset: s.in.Offset() + int64(len(s.in.Bytes())),
			Expected: "a header of 13 bytes", Err: io.ErrUnexpectedEOF}
	}
	h := s.in.Bytes()
	p, err := ParseProperties(h[:PropertiesSize])
	if err != nil {
		return err
	}
	s.props = p
	s.size = -1
	if n := binary.LittleEndian.Uint64(h[PropertiesSize:]); n != math.MaxUint64 {
		s.size = core.Clamp(n)
	}
	s.in.Advance(headerSize)
	s.header = true
	return nil
}

// start checks the declared sizes against the limits and prepares the decoder.
func (s *stream) start() error {
	s.started = true
	l := s.config.limits
	ratio := l
	if ratio.MaxExpansionRatio == 0 {
		ratio.MaxExpansionRatio = Unlimited
	}
	format := s.format()
	s.meter = core.NewMeter(ratio, format, "")
	if s.kind == kindFile {
		if err := s.readHeader(); err != nil {
			return err
		}
	}
	dict, lit := s.dict, 0x300<<4
	if s.kind != kindLZMA2 {
		dict, lit = s.props.DictionarySize, 0x300<<(s.props.LC+s.props.LP)
	}
	if err := core.CheckWindow(l, format, uint64(dict), DefaultMaxDictionarySize); err != nil {
		return err
	}
	window := uint64(dict)
	if s.size >= 0 {
		if s.size > s.meter.Room() {
			return &LimitError{Format: format, Limit: "MaxTotalSize", Max: s.meter.Room(), Value: s.size}
		}
		window = min(window, uint64(s.size))
	}
	if err := core.CheckMemory(l, format, window+2*uint64(lit), Unlimited); err != nil {
		return err
	}
	if s.kind == kindLZMA2 {
		s.dec.StartLZMA2(&s.in, &s.meter, format, dict)
	} else {
		p := s.props
		s.dec.StartLZMA(&s.in, &s.meter, format, p.LC, p.LP, p.PB, dict, s.size)
	}
	return nil
}

// finish is called at the end of the data.
func (s *stream) finish() error {
	if !s.config.trailing {
		if s.in.Fill(1) {
			return &FormatError{Format: s.format(), Offset: s.in.Offset(), Expected: "the end of the input"}
		}
		if err := s.in.Err(); err != nil {
			return err
		}
	}
	return io.EOF
}

func (s *stream) next() {
	if !s.started {
		if s.err = s.start(); s.err != nil {
			return
		}
	}
	s.pending, s.err = s.dec.Next()
	if s.err == io.EOF {
		s.err = s.finish()
	}
}

// leave ends a call that Enter began.
func (s *stream) leave() {
	if s.guard.Leave() {
		_ = s.close()
		s.guard.Released()
	}
}

// Read implements io.Reader. Input that ends early gives an error matching
// ErrFormat and io.ErrUnexpectedEOF, never io.EOF. An error is permanent until
// Reset.
func (s *stream) Read(p []byte) (int, error) {
	if err := s.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer s.leave()
	return s.read(p)
}

func (s *stream) read(p []byte) (int, error) {
	if !s.open {
		return 0, fs.ErrClosed
	}
	for len(s.pending) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		s.next()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (s *stream) WriteTo(w io.Writer) (total int64, err error) {
	if err := s.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer s.leave()
	return s.writeTo(w)
}

func (s *stream) writeTo(w io.Writer) (total int64, err error) {
	if !s.open {
		return 0, fs.ErrClosed
	}
	for {
		if len(s.pending) > 0 {
			n, err := w.Write(s.pending)
			total += int64(n)
			s.pending = s.pending[n:]
			if err == nil && len(s.pending) > 0 {
				err = io.ErrShortWrite
			}
			if err != nil {
				return total, err
			}
		}
		switch s.err {
		case nil:
			s.next()
		case io.EOF:
			if len(s.pending) == 0 {
				return total, nil
			}
		default:
			if len(s.pending) == 0 {
				return total, s.err
			}
		}
	}
}

// Close reports the decoding error met, if any, and drops the buffers; Reset
// makes the reader usable again. It does not close the underlying reader.
func (s *stream) Close() error {
	if !s.guard.Close() {
		return nil
	}
	defer s.guard.Released()
	return s.close()
}

func (s *stream) close() error {
	err := s.err
	s.in, s.dec, s.pending, s.open = lzmadec.Input{}, lzmadec.Decoder{}, nil, false
	if err == io.EOF {
		return nil
	}
	return err
}

// InputOffset returns the number of compressed bytes used since Reset.
func (s *stream) InputOffset() int64 { return s.in.Offset() }

// Buffered returns the bytes read from the underlying reader and not used. The
// slice is valid until the next call of another method.
func (s *stream) Buffered() []byte {
	if !s.open {
		return nil
	}
	return s.in.Bytes()
}

// Reader decompresses LZMA data from an io.Reader: a .lzma file from NewReader,
// a bare stream from NewRawReader. It reads ahead, and returns what it has
// decoded before waiting for more input. It is not safe for concurrent use.
//
// By default bytes after the end of the data are an error.
//
// The zero Reader reads the .lzma format and can be used after Reset. Before
// that, and after Close, reading fails with fs.ErrClosed.
type Reader struct{ stream }

// NewReader returns a Reader of a .lzma file. Nothing is read until the first
// use.
//
// Output is limited to 1 GiB in all, and reading past that is a LimitError;
// WithLimits changes it, with Unlimited for none.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	z := &Reader{stream{config: configure(opts)}}
	z.reset(r)
	return z
}

// NewRawReader returns a Reader of a bare LZMA stream, as 7z and zip files hold
// them. size is the length of the data; -1, or any negative value, means it is
// not known and the stream ends with a marker. It fails if the properties are
// out of range; a dictionary over the limit is reported by the first Read.
func NewRawReader(r io.Reader, p Properties, size int64, opts ...ReaderOption) (*Reader, error) {
	z := &Reader{stream{config: configure(opts)}}
	if err := z.ResetRaw(r, p, size); err != nil {
		return nil, err
	}
	return z, nil
}

// Reset starts over on r, with the same format, properties, size and options.
func (z *Reader) Reset(r io.Reader) {
	if z.kind == kindFile {
		z.size = -1
	}
	z.reset(r)
}

// ResetRaw starts over on r as NewRawReader would, keeping the options and
// buffers.
func (z *Reader) ResetRaw(r io.Reader, p Properties, size int64) error {
	if err := p.check(); err != nil {
		return err
	}
	z.kind, z.props, z.size = kindRaw, p, max(size, -1)
	z.reset(r)
	return nil
}

// Header is what the header of a .lzma file says.
type Header struct {
	Properties Properties
	Size       int64 // uncompressed; -1 if the stream ends with a marker instead
}

// Header reads the header if nothing has yet and returns it. For a bare stream
// it returns what the Reader was made with.
func (z *Reader) Header() (Header, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return Header{}, err
	}
	defer z.leave()
	return z.doHeader()
}

func (z *Reader) doHeader() (Header, error) {
	if !z.open {
		return Header{}, fs.ErrClosed
	}
	if !z.started {
		z.err = z.start()
	}
	if z.kind == kindFile && !z.header {
		return Header{}, z.err
	}
	return Header{Properties: z.props, Size: z.size}, nil
}

// LZMA2Reader decompresses a sequence of LZMA2 chunks, up to and including its
// end byte, from an io.Reader. It reads ahead. It is not safe for concurrent
// use.
//
// By default bytes after the end byte are an error.
//
// The zero LZMA2Reader has property 0, a 4 KiB dictionary, and can be used
// after Reset.
type LZMA2Reader struct{ stream }

// NewLZMA2Reader returns a reader of chunks whose dictionary has the given
// property byte, at most 40; see DictionarySize.
func NewLZMA2Reader(r io.Reader, property byte, opts ...ReaderOption) (*LZMA2Reader, error) {
	z := &LZMA2Reader{stream{config: configure(opts), kind: kindLZMA2, size: -1}}
	if err := z.ResetProperty(r, property); err != nil {
		return nil, err
	}
	return z, nil
}

// Reset starts over on r, with the same property and options.
func (z *LZMA2Reader) Reset(r io.Reader) {
	z.kind, z.size = kindLZMA2, -1
	z.reset(r)
}

// ResetProperty starts over on r with another property byte, keeping the
// options and buffers.
func (z *LZMA2Reader) ResetProperty(r io.Reader, property byte) error {
	dict, err := DictionarySize(property)
	if err != nil {
		return err
	}
	z.kind, z.dict, z.size = kindLZMA2, dict, -1
	z.reset(r)
	return nil
}

var streams = sync.Pool{New: func() any { return new(stream) }}

func decompress(dst, src []byte, set func(*stream)) ([]byte, error) {
	s := streams.Get().(*stream)
	defer func() {
		s.in.Release()
		s.dec.Release()
		s.config, s.props, s.err, s.pending = readerConfig{}, Properties{}, nil, nil
		streams.Put(s)
	}()
	s.size, s.started = -1, false
	set(s)
	s.in.ResetBytes(src)
	if err := s.start(); err != nil {
		return dst, err
	}
	s.dec.SetOutput(dst, len(src))
	for {
		if _, err := s.dec.Next(); err != nil {
			if err == io.EOF {
				err = s.finish()
			}
			if err != io.EOF {
				return dst, err
			}
			return s.dec.Output(), nil
		}
	}
}

// Decompress appends the content of the .lzma file src to dst and returns the
// extended slice. It does not allocate if dst has room for the content. On error
// it returns dst as it was passed. It is safe for concurrent use.
func Decompress(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	return decompress(dst, src, func(s *stream) { s.kind, s.config = kindFile, configure(opts) })
}

// DecompressRaw is Decompress for a bare LZMA stream; see NewRawReader.
func DecompressRaw(dst, src []byte, p Properties, size int64, opts ...ReaderOption) ([]byte, error) {
	if err := p.check(); err != nil {
		return dst, err
	}
	return decompress(dst, src, func(s *stream) {
		s.kind, s.config, s.props, s.size = kindRaw, configure(opts), p, max(size, -1)
	})
}

// DecompressLZMA2 is Decompress for a sequence of LZMA2 chunks; see
// NewLZMA2Reader.
func DecompressLZMA2(dst, src []byte, property byte, opts ...ReaderOption) ([]byte, error) {
	dict, err := DictionarySize(property)
	if err != nil {
		return dst, err
	}
	return decompress(dst, src, func(s *stream) { s.kind, s.config, s.dict = kindLZMA2, configure(opts), dict })
}
