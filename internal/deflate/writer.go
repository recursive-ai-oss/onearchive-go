package deflate

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"io"
	"slices"
	"sync"
)

// EncodeOptions configures an encoder.
type EncodeOptions struct {
	Strategy Strategy
	Dict     []byte
}

var errClosed = errors.New("write after Close")

// Writer compresses one unit to an io.Writer.
type Writer struct {
	enc    encoder
	format Format
	opt    EncodeOptions
	w      io.Writer

	// Header is the gzip header, read when the first bytes are written.
	Header GzipHeader

	buf     []byte // history, then input not yet compressed
	start   int    // where that input begins
	segment int
	written bool // the header has been produced
	sum     uint32
	size    uint32
	err     error
	closed  bool
}

func checkLevel(f Format, level int, s Strategy) error {
	highest := BestCompression
	if f == Raw64 {
		highest = len(wideLevels) - 1
	}
	if level < NoCompression || level > highest {
		return fmt.Errorf("%v: compression level %d is not in 0 to %d", f, level, highest)
	}
	if s > FixedCodes {
		return fmt.Errorf("%v: unknown strategy %d", f, s)
	}
	return nil
}

// Init configures a Writer and resets it to write to w.
func (z *Writer) Init(f Format, w io.Writer, level int, opt EncodeOptions) error {
	if err := checkLevel(f, level, opt.Strategy); err != nil {
		return err
	}
	z.format, z.opt = f, opt
	z.enc.configure(f, level, opt.Strategy)
	z.segment = segmentFor(z.enc.level)
	z.Reset(w)
	return nil
}

// Reset starts a new unit on w.
func (z *Writer) Reset(w io.Writer) {
	z.w, z.err, z.closed, z.written = w, nil, false, false
	z.Header = GzipHeader{OS: 255}
	z.size, z.sum = 0, 0
	if z.format == Zlib {
		z.sum = 1
	}
	z.enc.bw.out, z.enc.bw.acc, z.enc.bw.n = z.enc.bw.out[:0], 0, 0
	z.enc.forget()
	d := z.opt.Dict[max(0, len(z.opt.Dict)-z.format.window()):]
	z.buf = append(z.buf[:0], d...)
	z.start = len(d)
}

// check reports why nothing more can be written.
func (z *Writer) check() error {
	switch {
	case z.err != nil:
		return z.err
	case z.w == nil || z.segment == 0:
		return fmt.Errorf("%v: Writer used before Reset", z.format)
	case z.closed:
		return fmt.Errorf("%v: %w", z.format, errClosed)
	}
	return nil
}

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) {
	if err := z.check(); err != nil {
		return 0, err
	}
	total := len(p)
	for len(p) > 0 {
		// A full segment waits for more input, to know it is not the last.
		room := z.segment - (len(z.buf) - z.start)
		if room == 0 {
			if err := z.compress(false); err != nil {
				return total - len(p), err
			}
			continue
		}
		n := min(room, len(p))
		z.buf = append(z.buf, p[:n]...)
		p = p[n:]
	}
	return total, nil
}

// compress encodes the pending input, writes what is complete and keeps the
// window as history.
func (z *Writer) compress(final bool) error {
	if !z.written {
		z.written = true
		z.enc.bw.out = appendHeader(z.enc.bw.out, z.format, z.enc.level, &z.opt, &z.Header)
	}
	fresh := z.buf[z.start:]
	z.size += uint32(len(fresh))
	z.sum = checksum(z.format, z.sum, fresh)
	z.enc.segment(z.buf, z.start, final)
	if n := len(z.buf) - z.format.window(); n > 0 {
		z.buf = z.buf[:copy(z.buf, z.buf[n:])]
		z.enc.slide(n)
	}
	z.start = len(z.buf)
	return z.drain()
}

func (z *Writer) drain() error {
	out := z.enc.bw.out
	if len(out) == 0 {
		return nil
	}
	n, err := z.w.Write(out)
	if err == nil && n < len(out) {
		err = io.ErrShortWrite
	}
	z.enc.bw.out, z.err = out[:0], err
	return err
}

// Flush compresses the pending input and ends it with an empty stored block, so
// that all of it can be decoded. With full set the history is dropped too.
func (z *Writer) Flush(full bool) error {
	if err := z.check(); err != nil {
		return err
	}
	if len(z.buf) > z.start || !z.written {
		if err := z.compress(false); err != nil {
			return err
		}
	}
	z.enc.bw.reserve(48)
	z.enc.bw.bits(0, 3)
	z.enc.bw.align()
	z.enc.bw.out = append(z.enc.bw.out, 0, 0, 0xFF, 0xFF)
	if full {
		z.enc.forget()
		z.buf, z.start = z.buf[:0], 0
	}
	return z.drain()
}

// Close ends the unit. Closing again does nothing.
func (z *Writer) Close() error {
	if z.closed || z.err != nil {
		return z.err
	}
	if err := z.check(); err != nil {
		return err
	}
	if err := z.compress(true); err != nil {
		return err
	}
	z.closed = true
	z.enc.bw.align()
	z.enc.bw.out = appendTrailer(z.enc.bw.out, z.format, z.sum, z.size)
	return z.drain()
}

func checksum(f Format, sum uint32, p []byte) uint32 {
	switch f {
	case Zlib:
		return updateAdler(sum, p)
	case Gzip:
		return crc32.Update(sum, crc32.IEEETable, p)
	}
	return 0
}

func appendHeader(out []byte, f Format, level int, opt *EncodeOptions, g *GzipHeader) []byte {
	switch f {
	case Zlib:
		// RFC 1950 2.2: a 32 KiB window, FLEVEL, and a check on the pair.
		var flevel uint
		switch {
		case level < 2 || opt.Strategy == HuffmanOnly || opt.Strategy == RunLength:
		case level < 6:
			flevel = 1
		case level == 6:
			flevel = 2
		default:
			flevel = 3
		}
		flg := flevel << 6
		if opt.Dict != nil {
			flg |= 0x20
		}
		flg += (31 - (0x78<<8|flg)%31) % 31
		out = append(out, 0x78, byte(flg))
		if opt.Dict != nil {
			out = binary.BigEndian.AppendUint32(out, adler32.Checksum(opt.Dict))
		}
	case Gzip:
		// RFC 1952 2.3.
		start := len(out)
		flg := g.Flags & (FlagText | FlagHCRC)
		if g.Extra != nil {
			flg |= FlagExtra
		}
		if g.Name != nil {
			flg |= FlagName
		}
		if g.Comment != nil {
			flg |= FlagComment
		}
		var xfl byte
		if level >= 9 {
			xfl = 2
		} else if level == 1 {
			xfl = 4
		}
		out = append(out, 0x1f, 0x8b, 8, flg)
		out = binary.LittleEndian.AppendUint32(out, g.ModTime)
		out = append(out, xfl, g.OS)
		if g.Extra != nil {
			out = binary.LittleEndian.AppendUint16(out, uint16(len(g.Extra)))
			out = append(out, g.Extra...)
		}
		if g.Name != nil {
			out = append(append(out, g.Name...), 0)
		}
		if g.Comment != nil {
			out = append(append(out, g.Comment...), 0)
		}
		if flg&FlagHCRC != 0 {
			out = binary.LittleEndian.AppendUint16(out, uint16(crc32.ChecksumIEEE(out[start:])))
		}
	}
	return out
}

func appendTrailer(out []byte, f Format, sum, size uint32) []byte {
	switch f {
	case Zlib:
		out = binary.BigEndian.AppendUint32(out, sum)
	case Gzip:
		out = binary.LittleEndian.AppendUint32(out, sum)
		out = binary.LittleEndian.AppendUint32(out, size)
	}
	return out
}

// Bound is the most bytes that n bytes can compress to in one unit without
// flushes, a dictionary identifier or gzip header fields, with room to spare for
// the writer to work in.
func Bound(f Format, n int) int {
	return n + n/512 + 64 + [...]int{0, 6, 18, 0}[f]
}

var writers = sync.Pool{New: func() any { return new(Writer) }}

type appender struct{ b []byte }

func (a *appender) Write(p []byte) (int, error) {
	a.b = append(a.b, p...)
	return len(p), nil
}

// Compress appends src as one unit to dst. It does not allocate if dst has room
// for Bound bytes. header may be nil.
func Compress(f Format, dst, src []byte, level int, opt EncodeOptions, header *GzipHeader) ([]byte, error) {
	if err := checkLevel(f, level, opt.Strategy); err != nil {
		return dst, err
	}
	z := writers.Get().(*Writer)
	defer writers.Put(z)
	if opt.Dict != nil {
		// The history precedes the input, so both go through the window.
		a := &appender{dst}
		_ = z.Init(f, a, level, opt)
		defer func() { z.w, z.opt = nil, EncodeOptions{} }()
		if header != nil {
			z.Header = *header
			defer func() { z.Header = GzipHeader{} }()
		}
		if _, err := z.Write(src); err != nil {
			return dst, err
		}
		if err := z.Close(); err != nil {
			return dst, err
		}
		return a.b, nil
	}
	// Without one the input is compressed where it lies, segment by segment,
	// straight into dst.
	e := &z.enc
	own := e.bw.out
	e.configure(f, level, opt.Strategy)
	e.forget()
	if header == nil {
		header = &GzipHeader{OS: 255}
	}
	e.bw.out, e.bw.acc, e.bw.n = appendHeader(dst, f, level, &opt, header), 0, 0
	segment := segmentFor(e.level)
	if level == 0 {
		e.bw.out = slices.Grow(e.bw.out, len(src)+5*(len(src)/segment+1)+8)
	}
	var sum uint32
	if f == Zlib {
		sum = 1
	}
	for off, lo := 0, 0; ; off += segment {
		from := max(0, off-f.window())
		e.slide(from - lo)
		lo = from
		end := min(off+segment, len(src))
		sum = checksum(f, sum, src[off:end])
		e.segment(src[from:end], off-from, end == len(src))
		if end == len(src) {
			break
		}
	}
	e.bw.align()
	out := appendTrailer(e.bw.out, f, sum, uint32(len(src)))
	e.bw.out = own[:0]
	return out, nil
}
