package zip

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

// StreamReader reads an archive forward, from input that cannot seek, using the
// local headers only (APPNOTE 4.3.7). Next moves to the next entry and Read
// reads its content.
//
// The central directory is never read, so it is weaker than Reader: entries
// have no comment, no attributes and no version made by, a symbolic link looks
// like a file holding its target, entries the directory has dropped are still
// seen, and nothing checks the directory against what was read. Data in front
// of the archive is not allowed, unless WithRecovery passes over it. Encrypted
// entries are decrypted with WithPassword, if the header states their size. Use
// Reader when the input can seek.
//
// It reads ahead of the entry it is on, and does not close the input. It is not
// safe for concurrent use: while a Read is running, Next, OpenRaw and another
// Read return an error.
type StreamReader struct {
	cfg   readerConfig
	in    peekReader
	ctx   context.Context
	cur   *streamEntry
	err   error // no further entry can be read
	count uint64
	total int64 // expanded bytes: declared, or produced when not declared
	off   int64 // of the next header, for errors

	// Recovery.
	damage       damageLog
	budget, left int64 // bytes that may be passed over or examined again
	rewound      bool  // looking again at the data of a damaged entry

	guard core.Guard // one call reads at a time
}

type streamEntry struct {
	content
	h    Header
	data *limited // the compressed data; nil if its length is not known
	err  error    // why the entry cannot be read

	// open, until the first read, sets up what decrypts and decodes the data.
	open func() error

	start, dataStart int64 // offsets of the header and the data
	damaged          bool  // recorded as such

	begun, raw bool // Read, or OpenRaw, has been called
}

// NewStreamReader returns a StreamReader on r. It takes the options of
// NewReader; WithLazyDirectory and WithMaxDirectorySize have no effect. Nothing
// is read until the first call to Next.
//
// With WithRecovery, Next passes over damage: where no local header is where one
// is expected it scans forward for the next, and an entry whose data is damaged
// does not end the archive. Reading such an entry still returns its error.
// Damage lists what was found. If the scan goes past WithMaxRecoveryBytes, Next
// returns the *LimitError, the entries before it having been handed out, and
// the last record of Damage is a SearchCut. A damaged entry can hide entries behind it that
// a Reader, which can seek back, would find: only the last 64 KiB are looked at
// again. Next fails if the input holds no entry at all.
func NewStreamReader(r io.Reader, opts ...ReaderOption) *StreamReader {
	s := &StreamReader{in: peekReader{r: r, step: firstStep}}
	for _, o := range opts {
		o(&s.cfg)
	}
	s.budget = core.Resolve(s.cfg.maxRecoveryBytes, defaultMaxRecoveryBytes)
	s.left = s.budget
	return s
}

// Next skips what is left of the current entry and returns the header of the
// next one. It returns io.EOF where the central directory starts.
//
// When the flags have FlagDataDescriptor the CRC-32 and sizes may follow the
// data: they are zero in the returned Header until Read has returned io.EOF.
// Skipping such an entry means decompressing it.
//
// An entry that cannot be read, because its method or encryption is not
// supported, its password is missing or wrong, or it is encrypted and its size
// follows its data, is returned too; Read reports why. Next can pass over it
// only if its size is known or, with WithRecovery, by looking for the next
// header.
func (s *StreamReader) Next() (*Header, error) {
	return s.NextContext(context.Background())
}

// NextContext is Next; it, and reads of the entry it returns, fail with ctx's
// error once ctx is done.
func (s *StreamReader) NextContext(ctx context.Context) (*Header, error) {
	// Moving on gives the decoder back, which a running Read is still using.
	if err := s.guard.Enter(nil); err != nil {
		return nil, err
	}
	defer s.guard.Leave()
	if s.err != nil {
		return nil, s.err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.ctx = ctx
	if err := s.skip(); err != nil {
		s.err = err
		return nil, err
	}
	var e *streamEntry
	err := s.locate()
	if err == nil {
		e, err = s.header()
	}
	if err != nil {
		s.err = err
		return nil, err
	}
	s.cur = e
	return &e.h, nil
}

// Read reads the content of the current entry. The last read checks the size
// and CRC-32. It returns io.EOF when there is no current entry. After OpenRaw it
// fails with an error matching fs.ErrInvalid.
func (s *StreamReader) Read(p []byte) (int, error) {
	if err := s.guard.Enter(nil); err != nil {
		return 0, err
	}
	defer s.guard.Leave()
	e := s.cur
	switch {
	case e == nil:
		return 0, io.EOF
	case e.raw:
		return 0, &fs.PathError{Op: "read", Path: e.h.Name, Err: fs.ErrInvalid}
	}
	e.begun = true
	n, err := e.read(p)
	if err != nil && err != io.EOF {
		s.note(e, err)
	}
	return n, err
}

func (e *streamEntry) read(p []byte) (int, error) {
	if e.open != nil && e.err == nil {
		e.err = e.open()
		e.open = nil
	}
	if e.err != nil {
		return 0, e.err
	}
	return e.Read(p)
}

// OpenRaw returns the current entry's CompressedSize stored bytes as they are,
// for Writer.CreateRaw with the Header that Next returned, which copies the
// entry without decompressing it. Nothing is decrypted or decompressed, so it
// works for any method and needs no password. MaxEntrySize and MaxTotalSize
// bound the stored bytes too.
//
// Only the length of the bytes is checked: input that ends early is an error
// matching ErrFormat and io.ErrUnexpectedEOF. CRC-32, the size, authentication
// codes and the compressed data itself are not looked at, so damage in them is
// copied, and a wrong compressed size in the header is followed. The central
// directory is never read.
//
// An entry with FlagDataDescriptor has its CRC-32, and usually its sizes, after
// the data: it gives an error matching ErrUnsupported, and can still be Read.
//
// OpenRaw is called once, before any Read of the entry, and then replaces Read;
// otherwise, or with no current entry, the error matches fs.ErrInvalid. The
// reader is valid until the next call to Next, and fails with fs.ErrClosed
// after it.
//
// The local header has no comment, attributes or version made by, so CreateRaw
// gives the copy its defaults for them.
func (s *StreamReader) OpenRaw() (io.Reader, error) {
	if err := s.guard.Enter(nil); err != nil {
		return nil, err
	}
	defer s.guard.Leave()
	e := s.cur
	if e == nil {
		return nil, &fs.PathError{Op: "open", Path: "", Err: fs.ErrInvalid}
	}
	if e.begun || e.raw {
		return nil, &fs.PathError{Op: "open", Path: e.h.Name, Err: fs.ErrInvalid}
	}
	if e.h.Flags&FlagDataDescriptor != 0 {
		return nil, unsupported(e.h.Name, "raw copy, read forward, of an entry with a data descriptor")
	}
	var total int64
	if err := core.AddSize(s.cfg.limits, format, e.h.Name, uint64(e.h.CompressedSize), &total); err != nil {
		return nil, err
	}
	e.raw = true
	return &rawStream{s: s, e: e}, nil
}

// rawStream reads the stored bytes of an entry while it is the current one.
type rawStream struct {
	s *StreamReader
	e *streamEntry
}

func (r *rawStream) Read(p []byte) (int, error) {
	if err := r.s.guard.Enter(nil); err != nil {
		return 0, err
	}
	defer r.s.guard.Leave()
	if r.s.cur != r.e {
		return 0, fs.ErrClosed
	}
	if err := r.s.ctx.Err(); err != nil {
		return 0, err
	}
	// Without a descriptor the length of the data is always known.
	n, err := r.e.data.Read(p)
	if err != nil && err != io.EOF {
		r.s.note(r.e, err)
	}
	return n, err
}

// Damage lists what recovery has found so far, in the order it was found. It is
// empty for a clean archive and without WithRecovery.
func (s *StreamReader) Damage() []Damage {
	s.damage.mu.Lock()
	defer s.damage.mu.Unlock()
	return slices.Clone(s.damage.list)
}

// ended reports whether the input is over.
func (s *StreamReader) ended() bool { return s.in.err != nil && s.in.pos == len(s.in.buf) }

// damageable reports whether recovery can carry on past err.
func (s *StreamReader) damageable(err error) bool {
	return s.cfg.recovery && (errors.Is(err, ErrFormat) || errors.Is(err, ErrChecksum))
}

// note records that the data of e is damaged.
func (s *StreamReader) note(e *streamEntry, err error) {
	if !s.damageable(err) || e.damaged {
		return
	}
	e.damaged = true
	// A decoder that was looking for the end of its stream has read ahead: what
	// it used says where the problem was seen.
	end := s.in.at()
	if e.data == nil && e.dec != nil {
		if n := e.dec.consumed(); n >= 0 {
			end = min(end, e.dataStart+n)
		}
	}
	d := Damage{Kind: DamagedEntry, Offset: e.start, Length: end - e.start, Name: e.h.Name, Err: err}
	if s.ended() && errors.Is(err, io.ErrUnexpectedEOF) {
		d.Kind = Truncated
	}
	s.damage.add(d)
}

// skip passes over the rest of the current entry.
func (s *StreamReader) skip() error {
	e := s.cur
	if e == nil {
		return nil
	}
	s.cur = nil
	defer e.release()
	err := s.pass(e)
	if err != nil {
		if !s.damageable(err) {
			return err
		}
		s.note(e, err)
	}
	if !e.damaged {
		return nil
	}
	// A wrong size may have taken the input past entries that follow. Unless a
	// header is here, look again from the start of the data, if it is still held.
	b, err := s.in.peek(4)
	if err != nil || len(b) == 4 && isHeaderSignature(le32(b)) {
		return err
	}
	if back := s.in.at() - e.dataStart; back <= history {
		s.in.unread(int(back))
		s.off, s.rewound = e.dataStart, true
		return s.charge(back)
	}
	return nil
}

func isHeaderSignature(sig uint32) bool {
	return sig == sigLocal || sig == sigCentral || sig == sigEnd || sig == sigEnd64
}

// pass moves the input to the end of e.
func (s *StreamReader) pass(e *streamEntry) error {
	if e.data != nil {
		// The length is known: nothing needs decoding.
		buf := make([]byte, 32<<10)
		for e.data.n > 0 {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			if _, err := e.data.Read(buf); err != nil {
				return entryError(e.h.Name, e.off, err)
			}
		}
		if e.finish != nil && e.content.err != io.EOF {
			// A descriptor follows that was not read; its values cannot be
			// checked against data that was not decoded.
			return s.skipDescriptor(e)
		}
		return nil
	}
	if e.err != nil {
		// Recovery looks for the next header from here.
		if s.cfg.recovery {
			return nil
		}
		return e.err
	}
	buf := make([]byte, 32<<10)
	for {
		if _, err := e.read(buf); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func (s *StreamReader) truncated(expected string) error {
	return &FormatError{Format: format, Offset: s.off, Expected: expected, Err: io.ErrUnexpectedEOF}
}

func (s *StreamReader) read(p []byte, expected string) error {
	_, err := io.ReadFull(&s.in, p)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return s.truncated(expected)
	}
	s.off += int64(len(p))
	return err
}

// header reads a local header and sets up the entry it starts.
func (s *StreamReader) header() (*streamEntry, error) {
	sig, err := s.in.peek(4)
	if err != nil {
		return nil, err
	}
	if len(sig) < 4 {
		return nil, s.truncated("a local file header or the central directory")
	}
	switch le32(sig) {
	case sigLocal:
	case sigCentral, sigEnd, sigEnd64:
		return nil, io.EOF
	default:
		return nil, formatError("", s.off, "a local file header or the central directory")
	}
	s.count++
	if err := core.CheckEntries(s.cfg.limits, format, s.count); err != nil {
		return nil, err
	}
	off := s.off
	start := s.in.at()
	s.in.step = firstStep
	var head [localLen]byte
	if err := s.read(head[:], "a local file header"); err != nil {
		return nil, err
	}
	nameLen := int(le16(head[26:]))
	if err := core.CheckNameLength(s.cfg.limits, format, nameLen); err != nil {
		return nil, err
	}
	rest := make([]byte, nameLen+int(le16(head[28:])))
	if err := s.read(rest, "a name and extra field"); err != nil {
		return nil, err
	}

	e := &streamEntry{h: Header{
		ReaderVersion: le16(head[4:]),
		Flags:         le16(head[6:]),
		Method:        Method(le16(head[8:])),
		DOSTime:       le16(head[10:]),
		DOSDate:       le16(head[12:]),
		CRC32:         le32(head[14:]),
		RawName:       rest[:nameLen:nameLen],
		Extra:         rest[nameLen:],
	}}
	h := &e.h
	e.start, e.dataStart = start, s.in.at()
	h.Name = s.cfg.decodeText(h.RawName, h.Flags, h.Extra, extraUnicodePath)
	if err := core.CheckName(s.cfg.limits, format, h.Name); err != nil {
		return nil, err
	}
	h.setTimes()
	if s.cfg.recovery && h.ReaderVersion > maxVersion {
		s.damage.add(versionDamage(start, h.Name))
	}
	csize, size := uint64(le32(head[18:])), uint64(le32(head[22:]))
	if !zip64Fields(h.Extra, &size, &csize, nil, nil) {
		return nil, formatError(h.Name, off, "ZIP64 sizes in the local header")
	}
	h.CompressedSize, h.Size = core.Clamp(csize), core.Clamp(size)

	st := storedOf(h)
	k, method, cerr := st.encryption(h.Name, off)
	var c *codec
	if cerr == nil {
		c, cerr = codecOf(h.Name, method)
	}
	// With a descriptor the sizes are known only if the header states them,
	// which is what tells a reader where stored or encrypted data ends.
	descriptor := h.Flags&FlagDataDescriptor != 0
	known := !descriptor || (h.Method == Store || k != nil || cerr != nil) && h.CompressedSize > 0
	e.content = content{ctx: s.ctx, name: h.Name, off: off, size: -1, csize: -1, sum: !s.cfg.skipChecksum}
	switch {
	case known || cerr != nil:
	case k != nil:
		cerr = unsupported(h.Name, "encrypted entry whose size follows its data, read forward")
	case h.Method == Store:
		// An empty entry is the one whose descriptor follows at once.
		empty, err := s.emptyDescriptor()
		if err != nil {
			return nil, err
		}
		if !empty {
			cerr = unsupported(h.Name, "stored entry with a data descriptor and no size, read forward")
		} else {
			known = true
		}
	}
	e.err = cerr
	if descriptor {
		zip64, _ := findExtra(h.Extra, extraZip64)
		e.finish = func(c *content) error { return s.descriptor(e, c, zip64 != nil) }
	}

	if known {
		if err := core.AddSize(s.cfg.limits, format, h.Name, size, &s.total); err != nil {
			return nil, err
		}
		e.data = &limited{r: &s.in, n: h.CompressedSize, off: &s.off}
		e.src = e.data
		e.size, e.csize, e.want = h.Size, h.CompressedSize, h.CRC32
		if cerr != nil {
			return e, nil
		}
		if k != nil {
			if e.csize -= k.overhead(); e.csize < 0 {
				e.err = formatError(h.Name, off, "room for the encryption header")
			}
		}
		m := core.NewMeter(s.cfg.limits, format, h.Name)
		if err := m.Add(int(min(size, math.MaxInt)), h.CompressedSize); err != nil {
			e.err = err
		}
		if e.err == nil && c == nil && h.Size != e.csize {
			e.err = formatError(h.Name, off, "equal sizes for a stored entry")
		}
		e.open = func() error {
			if k != nil {
				d, err := openDecrypter(e.data, *k, h.CompressedSize, s.cfg.password, h.Name, off)
				if err != nil {
					return err
				}
				e.src, e.crypt = d, d
				e.sum = e.sum && k.aes.version != 2 // AE-2 stores no CRC-32
			}
			if c != nil {
				e.dec = c.open(e.src, decodeInfo{limits: s.cfg.limits, size: h.Size, flags: h.Flags})
				e.src = e.dec
			}
			return nil
		}
		return e, nil
	}

	if e.err != nil {
		return e, nil
	}
	// The compressed stream marks its own end. What the decoder reads past it
	// goes back to the input.
	e.dec = c.open(&s.in, decodeInfo{limits: s.cfg.limits, size: -1, flags: h.Flags, trailing: true})
	e.src = e.dec
	meter := core.NewMeter(s.cfg.limits, format, h.Name)
	maxTotal := core.Resolve(s.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
	e.meter = func(n int, consumed int64) error {
		if int64(n) > maxTotal-s.total {
			return &LimitError{Format: format, Entry: h.Name, Limit: "MaxTotalSize", Max: maxTotal, Value: s.total + int64(n)}
		}
		s.total += int64(n)
		return meter.Add(n, consumed)
	}
	return e, nil
}

// emptyDescriptor reports whether the input starts with the descriptor of an
// empty entry.
func (s *StreamReader) emptyDescriptor() (bool, error) {
	b, err := s.in.peek(16)
	if err != nil || len(b) < 16 {
		return false, err
	}
	return le32(b) == sigDescriptor && le32(b[4:]) == 0 && le32(b[8:]) == 0 && le32(b[12:]) == 0, nil
}

// descriptor reads the data descriptor (APPNOTE 4.3.9) after the data of e. The
// signature is optional and the sizes are 4 or 8 bytes; the layout taken is the
// one that agrees with what was decoded.
func (s *StreamReader) descriptor(e *streamEntry, c *content, zip64 bool) error {
	var csize int64
	if e.data != nil {
		csize = e.h.CompressedSize
	} else {
		s.in.unread(len(c.dec.unused()))
		csize = c.dec.consumed()
		s.off += csize
	}
	b, err := s.in.peek(24)
	if err != nil {
		return err
	}
	widths := [2]int{4, 8}
	if zip64 {
		widths = [2]int{8, 4}
	}
	for _, width := range widths {
		for _, skip := range [2]int{4, 0} {
			n := skip + 4 + 2*width
			if len(b) < n || skip == 4 && le32(b) != sigDescriptor {
				continue
			}
			d := b[skip:n]
			var stored, size uint64
			if width == 8 {
				stored, size = le64(d[4:]), le64(d[12:])
			} else {
				stored, size = uint64(le32(d[4:])), uint64(le32(d[8:]))
			}
			crc := le32(d)
			if stored != uint64(csize) || size != uint64(c.n) || c.sum && crc != c.crc {
				continue
			}
			e.h.CRC32, e.h.CompressedSize, e.h.Size = crc, csize, c.n
			c.want, c.size = crc, c.n
			if e.data == nil {
				c.csize = csize
			}
			s.in.discard(n)
			s.off += int64(n)
			return nil
		}
	}
	return formatError(e.h.Name, s.off, "a data descriptor that agrees with the data")
}

// skipDescriptor passes over the descriptor of an entry whose compressed size
// is known and whose data was not decoded.
func (s *StreamReader) skipDescriptor(e *streamEntry) error {
	b, err := s.in.peek(24)
	if err != nil {
		return err
	}
	zip64, _ := findExtra(e.h.Extra, extraZip64)
	width := 4
	if zip64 != nil {
		width = 8
	}
	n := 4 + 2*width
	if len(b) >= 4 && le32(b) == sigDescriptor {
		n += 4
	}
	if len(b) < n {
		return s.truncated("a data descriptor")
	}
	s.in.discard(n)
	s.off += int64(n)
	return nil
}

// limited is the next n bytes of the input. Ending early is an error.
type limited struct {
	r   io.Reader
	n   int64
	off *int64
}

func (l *limited) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	*l.off += int64(n)
	if err == io.EOF {
		err = nil
		if l.n > 0 {
			err = &FormatError{Format: format, Offset: *l.off, Expected: "entry data", Err: io.ErrUnexpectedEOF}
		}
	}
	return n, err
}

// peekReader is a reader that can look ahead and take bytes back.
type peekReader struct {
	r    io.Reader
	base int64  // of buf[0] in the input
	buf  []byte // buf[pos:] is read and not used; before it, what was last used
	pos  int
	step int   // most bytes the next Read hands out
	err  error // from r, once buf is used up
}

// history is how many used bytes are kept to be taken back: more than a
// decoder's input buffer holds. A Read starts small and doubles, so that taking
// back what a decoder read ahead costs no more than the entry it was reading.
const (
	history   = 64 << 10
	firstStep = 512
)

// fill reads from r until n bytes are waiting or r has failed.
func (p *peekReader) fill(n int) {
	if p.pos > 2*history {
		p.base += int64(p.pos - history)
		p.buf = p.buf[:copy(p.buf, p.buf[p.pos-history:])]
		p.pos = history
	}
	for empty := 0; len(p.buf)-p.pos < n && p.err == nil; {
		p.buf = slices.Grow(p.buf, 4096)
		m, err := p.r.Read(p.buf[len(p.buf):cap(p.buf)])
		p.buf = p.buf[:len(p.buf)+m]
		p.err = err
		if m == 0 && err == nil {
			if empty++; empty == 100 {
				p.err = io.ErrNoProgress
			}
		}
	}
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if p.pos == len(p.buf) {
		p.fill(1)
		if p.pos == len(p.buf) {
			return 0, p.err
		}
	}
	n := copy(b[:min(len(b), p.step)], p.buf[p.pos:])
	p.pos += n
	p.step = min(2*p.step, history)
	return n, nil
}

// peek returns the next n bytes without using them, or fewer at the end of the
// input. The error is one of the input's, other than io.EOF.
func (p *peekReader) peek(n int) ([]byte, error) {
	p.fill(n)
	if b := p.buf[p.pos:]; len(b) >= n {
		return b[:n], nil
	} else if p.err == io.EOF {
		return b, nil
	}
	return nil, p.err
}

// at is the offset in the input of the next byte.
func (p *peekReader) at() int64 { return p.base + int64(p.pos) }

func (p *peekReader) discard(n int) { p.pos += n }

// unread takes back the last n bytes used.
func (p *peekReader) unread(n int) { p.pos -= n }
