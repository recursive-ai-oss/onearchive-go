package zip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

type writerState struct {
	cfg     writerConfig
	w       io.Writer
	off     int64 // bytes written, so the offset of what comes next
	err     error // the output is unusable
	closed  bool
	open    *entryWriter
	dir     []byte // central directory records
	count   uint64
	comment string

	seek   io.WriteSeeker // nil if the output cannot seek
	base   int64          // position of offset 0 in it
	probed bool
	enc    encoder // reused from entry to entry
	encOf  Method
	crypt  encrypter
	sealed []byte // an entry's encrypted data
	buf    []byte // a local header and, for Add, the data
}

var (
	errWriterClosed = errors.New("zip: write after Close")
	errZip64        = errors.New("zip: ZIP64 is needed and WithZip64(Zip64Never) forbids it")
)

// plan is what a local header and a directory record are made from.
type plan struct {
	name, comment []byte
	extra         []byte // local, without ZIP64
	cextra        []byte // central, without ZIP64

	method           Method
	flags            uint16
	date, clock      uint16
	made, needed     uint16
	iattr            uint16
	eattr            uint32
	crc              uint32
	csize, size      uint64
	offset           int64
	zip64            bool // the local header has a ZIP64 field
	storedSizesKnown bool // state them although a descriptor follows

	// aes, with a strength, says the Writer encrypts the data: method is then
	// what compresses it, and the headers say 99.
	aes aesField
}

// wire returns the method the headers state and the AES record, if the Writer
// makes one.
func (p *plan) wire() (Method, []byte) {
	if p.aes.strength == 0 {
		return p.method, nil
	}
	f := p.aes
	f.method = p.method
	return AES, f.appendRecord(make([]byte, 0, aesRecordLen))
}

// setCRC states the content's CRC-32, which AE-2 leaves out.
func (p *plan) setCRC(crc uint32) {
	if p.aes.version == 2 {
		crc = 0
	}
	p.crc = crc
}

func (w *Writer) fail(err error) error {
	if w.state.err == nil {
		w.state.err = err
	}
	return err
}

func (w *Writer) output(p []byte) error {
	s := &w.state
	if s.err != nil {
		return s.err
	}
	n, err := s.w.Write(p)
	s.off += int64(n)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.err = err
	}
	return err
}

// next closes the entry still open and reports whether another can start.
func (w *Writer) next() error {
	s := &w.state
	switch {
	case s.err != nil:
		return s.err
	case s.closed:
		return errWriterClosed
	}
	if err := s.cfg.check(); err != nil {
		return err
	}
	if s.open != nil {
		return s.open.Close()
	}
	return nil
}

// seeker returns the output if local headers can be patched in it.
func (w *Writer) seeker() io.WriteSeeker {
	s := &w.state
	if !s.probed {
		s.probed = true
		if ws, ok := s.w.(io.WriteSeeker); ok {
			// A pipe has the method and cannot do it.
			if pos, err := ws.Seek(0, io.SeekCurrent); err == nil && pos >= s.off {
				s.seek, s.base = ws, pos-s.off
			}
		}
	}
	return s.seek
}

func isASCII(s []byte) bool {
	for _, c := range s {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// text fills the name and comment: the stored bytes where given, else UTF-8
// with bit 11 when it is more than ASCII (APPNOTE 4.4.4, Appendix D).
func (p *plan) text(h *Header, raw bool) error {
	p.name, p.comment = []byte(h.Name), []byte(h.Comment)
	encoded := [2]bool{true, true}
	if raw && h.RawName != nil {
		p.name, encoded[0] = h.RawName, false
	}
	if raw && h.RawComment != nil {
		p.comment, encoded[1] = h.RawComment, false
	}
	switch {
	case len(p.name) == 0 && encoded[0]:
		return errors.New("zip: empty entry name")
	case len(p.name) > max16:
		return errors.New("zip: entry name longer than 65535 bytes")
	case len(p.comment) > max16:
		return errors.New("zip: entry comment longer than 65535 bytes")
	}
	for i, b := range [...][]byte{p.name, p.comment} {
		if !encoded[i] {
			continue
		}
		if i == 0 && slices.Contains(b, 0) {
			return errors.New("zip: NUL in entry name")
		}
		if !isASCII(b) {
			if !utf8.Valid(p.name) && !encoded[0] || !utf8.Valid(p.comment) && !encoded[1] || !utf8.Valid(b) {
				return errors.New("zip: name or comment is not UTF-8")
			}
			p.flags |= FlagUTF8
		}
	}
	return nil
}

// filterExtra returns the records of extra without those with one of the IDs.
// What follows the last whole record is kept only if lenient.
func filterExtra(extra []byte, lenient bool, drop ...uint16) ([]byte, error) {
	var out []byte
	for len(extra) >= 4 {
		n := 4 + int(le16(extra[2:]))
		if n > len(extra) {
			break
		}
		if !slices.Contains(drop, le16(extra)) {
			out = append(out, extra[:n]...)
		}
		extra = extra[n:]
	}
	if len(extra) > 0 {
		if !lenient {
			return nil, errors.New("zip: extra field is not a chain of records")
		}
		out = append(out, extra...)
	}
	return out, nil
}

// dosTime converts t to an MS-DOS date and time in UTC, held to the years the
// format has (APPNOTE 4.4.6).
func dosTime(t time.Time) (date, clock uint16) {
	t = t.UTC()
	switch {
	case t.IsZero() || t.Year() < 1980:
		return 1<<5 | 1, 0
	case t.Year() > 2107:
		return 127<<9 | 12<<5 | 31, 23<<11 | 59<<5 | 29
	}
	return uint16((t.Year()-1980)<<9 | int(t.Month())<<5 | t.Day()),
		uint16(t.Hour()<<11 | t.Minute()<<5 | t.Second()/2)
}

func filetime(t time.Time) uint64 {
	return uint64(t.Unix()*1e7+int64(t.Nanosecond()/100)) + filetimeEpoch
}

// timeFields returns the extended timestamp and NTFS records for the local and
// the central header. The NTFS record (APPNOTE 4.5.5) is written when a time
// has a fraction of a second or does not fit 32 bits.
func timeFields(h *Header) (local, central []byte) {
	times := [...]time.Time{h.Modified, h.Accessed, h.Created}
	var flags byte
	var values []byte
	ntfs := false
	for i, t := range times {
		if t.IsZero() {
			continue
		}
		sec := t.Unix()
		fits := sec >= math.MinInt32 && sec <= math.MaxInt32
		if fits {
			flags |= 1 << i
			values = binary.LittleEndian.AppendUint32(values, uint32(sec))
		}
		ntfs = ntfs || !fits || t.Nanosecond() >= 100
	}
	if flags != 0 {
		local = append(binary.LittleEndian.AppendUint16(nil, extraTimestamp), byte(1+len(values)), 0, flags)
		local = append(local, values...)
		// The central record holds the modification time alone.
		n := 1 + 4*int(flags&1)
		central = append(binary.LittleEndian.AppendUint16(nil, extraTimestamp), byte(n), 0, flags)
		central = append(central, values[:n-1]...)
	}
	if ntfs {
		b := binary.LittleEndian.AppendUint16(nil, extraNTFS)
		b = binary.LittleEndian.AppendUint16(b, 32)
		b = binary.LittleEndian.AppendUint32(b, 0)
		b = binary.LittleEndian.AppendUint16(b, 1)
		b = binary.LittleEndian.AppendUint16(b, 24)
		for _, t := range times {
			if t.IsZero() {
				t = h.Modified
			}
			var v uint64
			if !t.IsZero() {
				v = filetime(t)
			}
			b = binary.LittleEndian.AppendUint64(b, v)
		}
		local, central = append(local, b...), append(central, b...)
	}
	return local, central
}

func (p *plan) attributes(h *Header) {
	p.made, p.eattr, p.iattr = h.CreatorVersion, h.ExternalAttrs, h.InternalAttrs
	if p.made == 0 {
		p.made = hostUnix<<8 | specVersion
		if p.eattr == 0 {
			if h.IsDir() {
				p.eattr = (stDir|0o755)<<16 | dosDirectory
			} else {
				p.eattr = (stRegular | 0o644) << 16
			}
		}
	}
}

// compose makes the plan of an entry whose data the Writer encodes, and returns
// its codec, nil for stored data.
func (w *Writer) compose(h *Header) (plan, *codec, int, error) {
	var p plan
	if h == nil {
		return p, nil, 0, fs.ErrInvalid
	}
	cfg := &w.state.cfg
	if cfg.encryption != NoEncryption && !h.IsDir() {
		p.aes = cfg.aes()
		p.flags |= FlagEncrypted
	}
	p.method = h.Method
	if h.IsDir() {
		p.method = Store
	}
	var c *codec
	level := 0
	if p.method != Store {
		if c = codecs[p.method]; c == nil {
			return p, nil, 0, unsupported(h.Name, "writing compression method "+p.method.String())
		}
		if level = c.defaultLevel; cfg.levelSet {
			level = cfg.level
		}
		if level < c.minLevel || level > c.maxLevel {
			return p, nil, 0, core.Invalid(fmt.Errorf("zip: %s has no compression level %d", p.method, level))
		}
		p.flags |= c.flags
	}
	if err := p.text(h, false); err != nil {
		return p, nil, 0, err
	}
	p.attributes(h)
	if p.made>>8 == hostUnix {
		switch p.eattr >> 16 & stType {
		case stFIFO, stChar, stBlock, stSocket:
			return p, nil, 0, unsupported(h.Name, "writing devices, FIFOs and sockets")
		}
	}
	p.date, p.clock = dosTime(h.Modified)
	if h.Modified.IsZero() && (h.DOSDate != 0 || h.DOSTime != 0) {
		p.date, p.clock = h.DOSDate, h.DOSTime
	}
	extra, err := filterExtra(h.Extra, false, extraZip64, extraTimestamp, extraNTFS, extraUnicodePath, extraAES)
	if err != nil {
		return p, nil, 0, err
	}
	local, central := timeFields(h)
	p.extra, p.cextra = append(local, extra...), append(central, extra...)
	p.needed = max(h.ReaderVersion, versionNeeded(p.method))
	if h.IsDir() {
		p.needed = max(p.needed, 20)
	}
	return p, c, level, nil
}

// place fixes the entry's offset and whether its local header needs ZIP64, and
// checks what that asks of the archive.
func (w *Writer) place(p *plan, large bool) error {
	s := &w.state
	p.offset = s.off
	p.zip64 = large || s.cfg.zip64 == Zip64Always
	if s.cfg.zip64 == Zip64Never && (large || p.offset >= max32 || s.count >= max16-1) {
		return errZip64
	}
	if p.zip64 || p.offset >= max32 {
		p.needed = max(p.needed, 45)
	}
	// The central record may gain 28 bytes of ZIP64 field.
	if len(p.extra)+20+aesRecordLen > max16 || len(p.cextra)+28+aesRecordLen > max16 {
		return errors.New("zip: extra field longer than 65535 bytes")
	}
	return nil
}

// appendLocal appends the local header (APPNOTE 4.3.7).
func appendLocal(b []byte, p *plan) []byte {
	crc, csize, size := p.crc, p.csize, p.size
	if p.flags&FlagDataDescriptor != 0 {
		crc = 0
		if !p.storedSizesKnown || p.zip64 {
			csize, size = 0, 0
		}
	}
	method, aesRecord := p.wire()
	var z []byte
	if p.zip64 {
		// With a descriptor the field holds zeros and so do the header's own
		// fields, which some readers insist on. Without one both say
		// 0xFFFFFFFF and the field has the sizes (4.5.3).
		z = binary.LittleEndian.AppendUint16(z, extraZip64)
		z = binary.LittleEndian.AppendUint16(z, 16)
		z = binary.LittleEndian.AppendUint64(z, size)
		z = binary.LittleEndian.AppendUint64(z, csize)
		if p.flags&FlagDataDescriptor == 0 {
			csize, size = max32, max32
		}
	}
	le := binary.LittleEndian
	b = le.AppendUint32(b, sigLocal)
	for _, v := range [...]uint16{p.needed, p.flags, uint16(method), p.clock, p.date} {
		b = le.AppendUint16(b, v)
	}
	for _, v := range [...]uint32{crc, uint32(csize), uint32(size)} {
		b = le.AppendUint32(b, v)
	}
	b = le.AppendUint16(b, uint16(len(p.name)))
	b = le.AppendUint16(b, uint16(len(z)+len(aesRecord)+len(p.extra)))
	b = append(b, p.name...)
	b = append(b, z...)
	b = append(b, aesRecord...)
	return append(b, p.extra...)
}

// record appends the entry's central directory record (APPNOTE 4.3.12).
func (w *Writer) record(p *plan) {
	le := binary.LittleEndian
	var z []byte
	saturate := func(v uint64) uint32 {
		if v >= max32 {
			z = le.AppendUint64(z, v)
			return max32
		}
		return uint32(v)
	}
	size := saturate(p.size)
	csize := saturate(p.csize)
	offset := saturate(uint64(p.offset))
	if z != nil {
		h := le.AppendUint16(le.AppendUint16(nil, extraZip64), uint16(len(z)))
		z = append(h, z...)
	}
	method, aesRecord := p.wire()
	b := le.AppendUint32(w.state.dir, sigCentral)
	for _, v := range [...]uint16{p.made, p.needed, p.flags, uint16(method), p.clock, p.date} {
		b = le.AppendUint16(b, v)
	}
	for _, v := range [...]uint32{p.crc, csize, size} {
		b = le.AppendUint32(b, v)
	}
	for _, v := range [...]int{len(p.name), len(z) + len(aesRecord) + len(p.cextra), len(p.comment), 0} {
		b = le.AppendUint16(b, uint16(v))
	}
	b = le.AppendUint16(b, p.iattr)
	b = le.AppendUint32(b, p.eattr)
	b = le.AppendUint32(b, offset)
	b = append(b, p.name...)
	b = append(b, z...)
	b = append(b, aesRecord...)
	b = append(b, p.cextra...)
	w.state.dir = append(b, p.comment...)
	w.state.count++
}

// descriptor writes the data descriptor (APPNOTE 4.3.9).
func (w *Writer) descriptor(p *plan) error {
	le := binary.LittleEndian
	b := le.AppendUint32(le.AppendUint32(make([]byte, 0, 24), sigDescriptor), p.crc)
	if p.zip64 {
		b = le.AppendUint64(le.AppendUint64(b, p.csize), p.size)
	} else {
		b = le.AppendUint32(le.AppendUint32(b, uint32(p.csize)), uint32(p.size))
	}
	return w.output(b)
}

// patch rewrites the CRC-32 and sizes of a local header already written.
func (w *Writer) patch(p *plan) error {
	s := &w.state
	le := binary.LittleEndian
	fields := le.AppendUint32(nil, p.crc)
	at := s.base + p.offset + 14
	write := func(b []byte, at int64) error {
		if f, ok := s.seek.(io.WriterAt); ok {
			_, err := f.WriteAt(b, at)
			return err
		}
		if _, err := s.seek.Seek(at, io.SeekStart); err != nil {
			return err
		}
		_, err := s.seek.Write(b)
		if err == nil {
			_, err = s.seek.Seek(s.base+s.off, io.SeekStart)
		}
		return err
	}
	if !p.zip64 {
		fields = le.AppendUint32(le.AppendUint32(fields, uint32(p.csize)), uint32(p.size))
	}
	if err := write(fields, at); err != nil {
		return w.fail(err)
	}
	if p.zip64 {
		// The field is the first of the extra field, after its ID and length.
		sizes := le.AppendUint64(le.AppendUint64(nil, p.size), p.csize)
		if err := write(sizes, s.base+p.offset+localLen+int64(len(p.name))+4); err != nil {
			return w.fail(err)
		}
	}
	return nil
}

// entryWriter is the content of the entry that is open.
type entryWriter struct {
	w        *Writer
	p        plan
	enc      encoder // nil for stored and raw data
	c        *codec
	level    int
	raw      bool
	dir      bool  // composed, and takes no content
	declared int64 // bytes that must be written; -1 if any number
	crc      uint32
	n        int64 // bytes written
	dataAt   int64 // output offset of the data
	started  bool  // the local header is out
	done     bool
	err      error // from Close
}

// sink counts the encoder's output into the archive.
type sink struct{ e *entryWriter }

func (s sink) Write(p []byte) (int, error) {
	if err := s.e.emit(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Data is encrypted in pieces of this size.
const sealStep = 64 << 10

// emit adds compressed data to the archive, encrypting it if the entry is.
func (e *entryWriter) emit(p []byte) error {
	if err := e.fits(int64(len(p))); err != nil {
		return err
	}
	if e.p.aes.strength == 0 {
		return e.w.output(p)
	}
	s := &e.w.state
	for len(p) > 0 {
		n := min(len(p), sealStep)
		s.sealed = s.crypt.seal(s.sealed[:0], p[:n])
		if err := e.w.output(s.sealed); err != nil {
			return err
		}
		p = p[n:]
	}
	return nil
}

// fits checks that n more bytes of compressed data can still be recorded.
func (e *entryWriter) fits(n int64) error {
	if !e.p.zip64 && e.w.state.off-e.dataAt+n >= max32 {
		return e.w.fail(e.tooLarge())
	}
	return nil
}

func (e *entryWriter) tooLarge() error {
	if e.w.state.cfg.zip64 == Zip64Never {
		return errZip64
	}
	return errors.New("zip: an entry of undeclared length reached 4 GiB without WithZip64(Zip64Always)")
}

// start writes the local header, and sets up the encoder for data to come.
func (e *entryWriter) start() error {
	e.started = true
	s := &e.w.state
	s.buf = appendLocal(s.buf[:0], &e.p)
	if err := e.w.output(s.buf); err != nil {
		return err
	}
	e.dataAt = s.off
	if e.p.aes.strength != 0 {
		head, err := s.crypt.start(e.p.aes, s.cfg.password, s.cfg.random)
		if err != nil {
			return e.w.fail(err)
		}
		if err := e.w.output(head); err != nil {
			return err
		}
	}
	if e.c != nil {
		e.enc = e.w.encoder(e.c, e.p.method, e.level)
		if err := e.enc.reset(sink{e}, e.declared, false); err != nil {
			return e.w.fail(err)
		}
	}
	return nil
}

// encoder returns the Writer's encoder for a method.
func (w *Writer) encoder(c *codec, m Method, level int) encoder {
	s := &w.state
	if s.enc == nil || s.encOf != m {
		s.enc, s.encOf = c.newEncoder(level, &s.cfg), m
	}
	return s.enc
}

// Write implements io.Writer.
func (e *entryWriter) Write(b []byte) (int, error) {
	s := &e.w.state
	switch {
	case s.err != nil:
		return 0, s.err
	case e.done:
		return 0, errors.New("zip: write to an entry that is closed")
	case len(b) == 0:
		return 0, nil
	case e.dir:
		// Nothing has been written for it, so the archive is still good.
		return 0, errors.New("zip: a directory has no content")
	case e.declared >= 0 && int64(len(b)) > e.declared-e.n:
		return 0, e.w.fail(errors.New("zip: more content than the declared size"))
	}
	if !e.started {
		if err := e.start(); err != nil {
			return 0, err
		}
	}
	e.n += int64(len(b))
	if !e.raw {
		e.crc = crc32.Update(e.crc, crc32.IEEETable, b)
		if !e.p.zip64 && e.n >= max32 {
			return 0, e.w.fail(e.tooLarge())
		}
	}
	if e.enc != nil {
		if _, err := e.enc.Write(b); err != nil {
			return 0, e.w.fail(err)
		}
		return len(b), nil
	}
	if err := e.emit(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Close ends the entry. Closing again returns the same result.
func (e *entryWriter) Close() error {
	if !e.done {
		e.done = true
		e.w.state.open = nil
		e.err = e.finish()
	}
	return e.err
}

func (e *entryWriter) finish() error {
	w, p := e.w, &e.p
	if w.state.err != nil {
		return w.state.err
	}
	if e.declared >= 0 && e.n != e.declared {
		return w.fail(errors.New("zip: less content than the declared size"))
	}
	if !e.started {
		if !e.raw {
			// No content: stored, with no data (APPNOTE 4.3.8).
			if e.c != nil {
				p.flags &^= e.c.flags
			}
			p.method, e.c = Store, nil
			// Encrypted, even nothing has stored bytes, whose length the header
			// does not have yet.
			if p.aes.strength == 0 {
				p.flags &^= FlagDataDescriptor
			}
		}
		if err := e.start(); err != nil {
			return err
		}
	}
	if e.enc != nil {
		if err := e.enc.Close(); err != nil {
			return w.fail(err)
		}
	}
	if p.aes.strength != 0 {
		if err := w.output(w.state.crypt.code()); err != nil {
			return err
		}
	}
	if !e.raw {
		p.setCRC(e.crc)
		p.size, p.csize = uint64(e.n), uint64(w.state.off-e.dataAt)
	}
	switch {
	case p.flags&FlagDataDescriptor != 0:
		if err := w.descriptor(p); err != nil {
			return err
		}
	case !e.raw && (e.n > 0 || p.aes.strength != 0):
		if err := w.patch(p); err != nil {
			return err
		}
	}
	w.record(p)
	return nil
}

func (w *Writer) create(h *Header) (io.WriteCloser, error) {
	if err := w.next(); err != nil {
		return nil, err
	}
	p, c, level, err := w.compose(h)
	if err != nil {
		return nil, err
	}
	e := &entryWriter{w: w, c: c, level: level, declared: -1}
	large := false
	switch {
	case h.IsDir():
		e.declared, e.dir = 0, true
	default:
		if h.Size > 0 {
			e.declared = h.Size
			bound := h.Size
			if c != nil && h.Size < max32 {
				bound = c.bound(h.Size)
			}
			if p.aes.strength != 0 && bound < max32 {
				bound += p.aes.overhead()
			}
			large = bound >= max32
		}
		mode := w.state.cfg.descriptors
		if mode == DescriptorAlways || w.seeker() == nil {
			if mode == DescriptorNever {
				return nil, errors.New("zip: the output cannot seek and WithDataDescriptors(DescriptorNever) forbids a descriptor")
			}
			p.flags |= FlagDataDescriptor
			p.needed = max(p.needed, 20)
			if p.method == Store && p.aes.strength == 0 && e.declared > 0 {
				p.storedSizesKnown, p.csize, p.size = true, uint64(e.declared), uint64(e.declared)
			}
		}
	}
	if err := w.place(&p, large); err != nil {
		return nil, err
	}
	e.p = p
	w.state.open = e
	if e.declared == 0 {
		if err := e.start(); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// Data is handed to the encoder in pieces of this size when a context can stop
// it.
const cancelStep = 1 << 20

func (w *Writer) add(ctx context.Context, h *Header, data []byte) error {
	if err := w.next(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return w.fail(err)
	}
	p, c, level, err := w.compose(h)
	if err != nil {
		return err
	}
	if h.IsDir() && len(data) > 0 {
		return errors.New("zip: a directory has no content")
	}
	if len(data) == 0 {
		if c != nil {
			p.flags &^= c.flags
		}
		p.method, c = Store, nil
	}
	p.size, p.csize = uint64(len(data)), uint64(len(data))
	p.setCRC(crc32.ChecksumIEEE(data))
	stored := data
	s := &w.state
	if c != nil {
		bound := c.bound(int64(len(data)))
		if bound > math.MaxInt {
			return errors.New("zip: entry too large for Add")
		}
		if c.compress != nil && (ctx.Done() == nil || len(data) <= cancelStep) {
			s.buf, err = c.compress(slices.Grow(s.buf[:0], int(bound)), data, level)
		} else {
			out := appendWriter(slices.Grow(s.buf[:0], int(bound)))
			enc := w.encoder(c, p.method, level)
			err = enc.reset(&out, int64(len(data)), true)
			for rest := data; len(rest) > 0 && err == nil; {
				if err = ctx.Err(); err != nil {
					return w.fail(err)
				}
				n := min(len(rest), cancelStep)
				_, err = enc.Write(rest[:n])
				rest = rest[n:]
			}
			if err == nil {
				err = enc.Close()
			}
			s.buf = out
		}
		if err != nil {
			return err
		}
		stored, p.csize = s.buf, uint64(len(s.buf))
	}
	inBuf := c != nil // stored is in s.buf
	if p.aes.strength != 0 {
		head, err := s.crypt.start(p.aes, s.cfg.password, s.cfg.random)
		if err != nil {
			return err
		}
		s.sealed = slices.Grow(s.sealed[:0], len(head)+len(stored)+aesCodeLen)
		s.sealed = s.crypt.seal(append(s.sealed, head...), stored)
		s.sealed = append(s.sealed, s.crypt.code()...)
		stored, p.csize, inBuf = s.sealed, uint64(len(s.sealed)), false
	}
	if err := w.place(&p, p.size >= max32 || p.csize >= max32); err != nil {
		return err
	}
	// The header goes after the data in the buffer, so that neither is moved.
	at := 0
	if inBuf {
		at = len(s.buf)
	}
	s.buf = appendLocal(s.buf[:at], &p)
	if inBuf {
		stored = s.buf[:at]
	}
	if err := w.output(s.buf[at:]); err != nil {
		return err
	}
	if err := w.output(stored); err != nil {
		return err
	}
	if cap(s.buf) > 4<<20 {
		s.buf = nil
	}
	if cap(s.sealed) > 4<<20 {
		s.sealed = nil
	}
	w.record(&p)
	return nil
}

type appendWriter []byte

func (a *appendWriter) Write(p []byte) (int, error) {
	*a = append(*a, p...)
	return len(p), nil
}

// verbatim makes the plan of an entry whose stored bytes are supplied.
func verbatim(h *Header) (plan, error) {
	var p plan
	if h == nil {
		return p, fs.ErrInvalid
	}
	if h.CompressedSize < 0 || h.Size < 0 {
		return p, errors.New("zip: negative size")
	}
	p.flags = h.Flags
	if err := p.text(h, true); err != nil {
		return p, err
	}
	extra, err := filterExtra(h.Extra, true, extraZip64)
	if err != nil {
		return p, err
	}
	p.extra, p.cextra = extra, extra
	p.method, p.crc = h.Method, h.CRC32
	p.csize, p.size = uint64(h.CompressedSize), uint64(h.Size)
	return p, nil
}

// bare refuses stored bytes that would put content in the clear in an archive
// that the options ask to be encrypted.
func (w *Writer) bare(p *plan) error {
	dir := p.size == 0 && (bytes.HasSuffix(p.name, []byte("/")) || bytes.HasSuffix(p.name, []byte(`\`)))
	if w.state.cfg.encryption == NoEncryption || p.flags&FlagEncrypted != 0 || dir {
		return nil
	}
	return fmt.Errorf("zip: %q is not encrypted, and WithEncryption is set: %w", p.name, fs.ErrInvalid)
}

// raise lifts "version needed" to what the entry's method and kind ask for.
func (p *plan) raise(version uint16, compression Method) {
	p.needed = max(version, versionNeeded(compression))
	if p.flags&(FlagEncrypted|FlagDataDescriptor) != 0 || bytes.HasSuffix(p.name, []byte("/")) || bytes.HasSuffix(p.name, []byte(`\`)) {
		p.needed = max(p.needed, 20)
	}
}

// startRaw writes the local header of a planned raw entry and opens it.
func (w *Writer) startRaw(p plan) (*entryWriter, error) {
	if p.method == Store && p.flags&FlagDataDescriptor != 0 {
		p.storedSizesKnown = true
	}
	if err := w.place(&p, p.size >= max32 || p.csize >= max32); err != nil {
		return nil, err
	}
	e := &entryWriter{w: w, p: p, raw: true, declared: int64(p.csize)}
	if err := e.start(); err != nil {
		return nil, err
	}
	w.state.open = e
	return e, nil
}

func (w *Writer) createRaw(h *Header) (io.WriteCloser, error) {
	if err := w.next(); err != nil {
		return nil, err
	}
	p, err := verbatim(h)
	if err != nil {
		return nil, err
	}
	if err := w.bare(&p); err != nil {
		return nil, err
	}
	p.attributes(h)
	p.date, p.clock = h.DOSDate, h.DOSTime
	if p.date == 0 && p.clock == 0 {
		p.date, p.clock = dosTime(h.Modified)
	}
	p.raise(h.ReaderVersion, h.Compression())
	e, err := w.startRaw(p)
	if err != nil {
		return nil, err
	}
	return e, nil
}

func (w *Writer) copy(ctx context.Context, src *Entry) error {
	if err := w.next(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return w.fail(err)
	}
	if src == nil || src.r == nil {
		return fs.ErrInvalid
	}
	// What describes the data is taken from what was read, not from fields the
	// caller may have changed.
	h := src.Header
	h.Method, h.Flags, h.CRC32 = src.st.method, h.Flags&^(FlagEncrypted|FlagDataDescriptor|FlagStrong), src.st.crc
	h.Flags |= src.st.flags & (FlagEncrypted | FlagDataDescriptor | FlagStrong)
	h.CompressedSize, h.Size = src.st.csize, src.st.size
	zipCrypto := h.Flags&(FlagEncrypted|FlagStrong) == FlagEncrypted && h.Method != AES
	if !zipCrypto {
		h.Flags &^= FlagDataDescriptor
	}
	p, err := verbatim(&h)
	if err != nil {
		return err
	}
	if err := w.bare(&p); err != nil {
		return err
	}
	p.made, p.eattr, p.iattr = h.CreatorVersion, h.ExternalAttrs, h.InternalAttrs
	p.date, p.clock = h.DOSDate, h.DOSTime
	p.raise(h.ReaderVersion, h.Compression())
	data, err := src.wholeData(ctx)
	if err != nil {
		return err
	}
	e, err := w.startRaw(p)
	if err != nil {
		return err
	}
	buf := make([]byte, min(src.st.csize, 64<<10))
	for rest := src.st.csize; rest > 0; {
		if err := ctx.Err(); err != nil {
			return w.fail(err)
		}
		b := buf[:min(rest, int64(len(buf)))]
		if err := src.r.src.ReadFull(b, data, "entry data"); err != nil {
			return w.fail(err)
		}
		if _, err := e.Write(b); err != nil {
			return err
		}
		data, rest = data+int64(len(b)), rest-int64(len(b))
	}
	return e.Close()
}

func (w *Writer) setComment(comment string) error {
	switch s := &w.state; {
	case s.err != nil:
		return s.err
	case s.closed:
		return errWriterClosed
	case len(comment) > max16:
		return errors.New("zip: archive comment longer than 65535 bytes")
	}
	w.state.comment = comment
	return nil
}

func (w *Writer) close() error {
	s := &w.state
	if s.closed {
		return s.err
	}
	if err := w.next(); err != nil {
		s.closed = true
		return w.fail(err)
	}
	s.closed = true
	start, size, count := uint64(s.off), uint64(len(s.dir)), s.count
	large := count >= max16 || start >= max32 || size >= max32
	if large && s.cfg.zip64 == Zip64Never {
		return w.fail(errZip64)
	}
	le := binary.LittleEndian
	var end []byte
	if large || s.cfg.zip64 == Zip64Always {
		// APPNOTE 4.3.14, 4.3.15.
		end = le.AppendUint32(end, sigEnd64)
		end = le.AppendUint64(end, end64Len-12)
		end = le.AppendUint16(le.AppendUint16(end, hostUnix<<8|specVersion), 45)
		end = le.AppendUint32(le.AppendUint32(end, 0), 0)
		for _, v := range [...]uint64{count, count, size, start} {
			end = le.AppendUint64(end, v)
		}
		end = le.AppendUint32(le.AppendUint32(end, sigLocator64), 0)
		end = le.AppendUint32(le.AppendUint64(end, start+size), 1)
	}
	// APPNOTE 4.3.16.
	n := uint16(min(count, max16))
	end = le.AppendUint32(end, sigEnd)
	for _, v := range [...]uint16{0, 0, n, n} {
		end = le.AppendUint16(end, v)
	}
	end = le.AppendUint32(end, uint32(min(size, max32)))
	end = le.AppendUint32(end, uint32(min(start, max32)))
	end = le.AppendUint16(end, uint16(len(s.comment)))
	end = append(end, s.comment...)
	if err := w.output(s.dir); err != nil {
		return err
	}
	s.dir, s.buf, s.sealed, s.enc = nil, nil, nil, nil
	return w.output(end)
}
