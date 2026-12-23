package zip

import (
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"slices"
	"sync"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// Recovery reads an archive whose central directory cannot be trusted from its
// local headers (APPNOTE 4.3.7). A header is taken where one is expected: at
// the start and where the entry before ends. Anywhere else one is looked for,
// and held to stricter checks, so that a signature in passing is not an entry.
// The data of an entry that is intact is never searched, which keeps the
// entries of a stored archive inside it from being listed.
//
// An entry is sure when its data is where the header says and something that
// can follow is after it, or when the data proves itself. What an unsure header
// declares never costs another entry: see count.

const defaultMaxRecoveryBytes = 1 << 30

// damageLog collects what recovery finds, while loading and while reading.
type damageLog struct {
	mu   sync.Mutex
	list []Damage
	seen map[int64]bool // entries already recorded, by offset
}

func (l *damageLog) add(d Damage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, d)
}

// entry records damage to an entry, once however often it is met.
func (l *damageLog) entry(d Damage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[d.Offset] {
		return
	}
	if l.seen == nil {
		l.seen = map[int64]bool{}
	}
	l.seen[d.Offset] = true
	l.list = append(l.list, d)
}

// note records an error met in an entry's header or data.
func (e *Entry) note(err error) {
	if !e.r.cfg.recovery || !errors.Is(err, ErrFormat) && !errors.Is(err, ErrChecksum) {
		return
	}
	d := Damage{Kind: DamagedEntry, Offset: e.Offset, Name: e.Name, Err: err,
		Length: max(min(e.st.end, e.r.src.Size)-e.Offset, 0)}
	if e.st.cut && e.st.end == e.r.src.Size {
		d.Kind = Truncated
	}
	e.r.damage.entry(d)
}

// recover loads the directory and, if it is unusable, scans the local headers.
// cut is set when the scan stopped at its limit and r holds what was found
// before; with err, r holds nothing of use.
func (r *Reader) recover(ctx context.Context) (cut, err error) {
	err = r.locate()
	if err == nil && r.shift > 0 {
		// An archive that begins with a local header has no stub in front of
		// it. A directory that says otherwise describes something else: an
		// archive stored inside one whose own end has been cut off.
		var stored bool
		if stored, err = r.signatureAt(0, sigLocal); err == nil && stored {
			err = formatError("", 0, "a central directory that describes the whole archive")
		}
	}
	if err == nil {
		err = r.load(ctx)
	}
	if err == nil || !scannable(err) {
		return nil, err
	}
	r.cfg.lazy = false
	r.entries, r.offsets, r.rawComment = nil, nil, nil
	r.damage.add(Damage{Kind: DirectoryUnusable, Err: err})
	s := scanner{r: r, ctx: ctx, budget: core.Resolve(r.cfg.maxRecoveryBytes, defaultMaxRecoveryBytes)}
	s.left = s.budget
	serr := s.scan()
	if s.cut != nil {
		total := r.src.Size
		r.damage.add(Damage{Kind: SearchCut, Offset: s.settled, Length: total - s.settled, Err: s.cut})
		return s.cut, nil
	}
	if serr != nil {
		return nil, serr
	}
	if len(r.entries) == 0 {
		return nil, err // nothing to recover
	}
	return nil, nil
}

// scannable reports whether an error of the directory leaves the local headers
// worth reading: it is damaged, or one of its fields makes a claim that damage
// would make. The scan applies the size limits again, to what it finds.
func scannable(err error) bool {
	var le *LimitError
	var ue *UnsupportedError
	return errors.Is(err, ErrFormat) ||
		errors.As(err, &le) && (le.Limit == "MaxEntrySize" || le.Limit == "MaxTotalSize") ||
		errors.As(err, &ue) && ue.Feature == spannedFeature
}

type scanner struct {
	r            *Reader
	ctx          context.Context
	budget, left int64 // bytes that may be passed over or examined again
	total        int64 // size counted for the entries found
	unsure       []counted
	settled      int64 // where the scan has got to: what is before is dealt with
	cut          *LimitError

	buf []byte // the input from off
	off int64
}

// view returns at least n bytes of input at pos, or all there is. The slice is
// valid until the next call.
func (s *scanner) view(pos int64, n int) ([]byte, error) {
	size := s.r.src.Size
	n = int(min(int64(n), max(size-pos, 0)))
	if pos >= s.off && pos+int64(n) <= s.off+int64(len(s.buf)) {
		return s.buf[pos-s.off:], nil
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	want := int(min(int64(max(n, 256<<10)), size-pos))
	s.buf = slices.Grow(s.buf[:0], want)[:want]
	s.off = pos
	if err := s.r.src.ReadFull(s.buf, pos, "archive data"); err != nil {
		s.buf = s.buf[:0]
		return nil, err
	}
	return s.buf, nil
}

func (s *scanner) charge(n int64) error {
	if n > s.left {
		s.cut = &LimitError{Format: format, Limit: "MaxRecoveryBytes", Max: s.budget, Value: s.budget - s.left + n}
		return s.cut
	}
	s.left -= n
	return nil
}

// local is a local header that parses.
type local struct {
	head        []byte // the 30 fixed bytes
	name, extra []byte
	csize, size uint64
}

func (l *local) dataAt(off int64) int64 {
	return off + localLen + int64(len(l.name)) + int64(len(l.extra))
}

var knownMethods = [...]uint16{0, 1, 2, 3, 4, 5, 6, 8, 9, 10, 12, 14, 18, 19, 20, 93, 94, 95, 96, 97, 98, 99}

// parse reads the local header at pos. found selects the checks for one that
// was searched for.
func (s *scanner) parse(pos int64, found bool) (*local, error) {
	b, err := s.view(pos, localLen)
	if err != nil || len(b) < localLen || le32(b) != sigLocal {
		return nil, err
	}
	n, ok := localHead(b, found)
	if !ok || int64(n) > s.r.src.Size-pos {
		return nil, nil
	}
	if found {
		if err := s.charge(int64(n - localLen)); err != nil {
			return nil, err
		}
	}
	if b, err = s.view(pos, n); err != nil {
		return nil, err
	}
	l, ok := localFields(bytes.Clone(b[:n]), found)
	if !ok {
		return nil, nil
	}
	return l, nil
}

// localHead reports whether the fixed bytes of a local header, the signature
// among them, look like one, and returns the length of the whole header. A
// header found by scanning is held to more than one where it is expected.
func localHead(b []byte, found bool) (int, bool) {
	nameLen := int(le16(b[26:]))
	n := localLen + nameLen + int(le16(b[28:]))
	// A version needed that no archive has does not rule out a header where
	// one is expected, if the rest of it is plausible.
	odd := le16(b[4:]) > maxVersion
	if nameLen == 0 {
		return n, false
	}
	if (found || odd) && !plausible(b) || found && (odd || n > 64<<10) {
		return n, false
	}
	return n, true
}

// maxVersion is the highest version needed a header is believed to have.
const maxVersion = 99

// plausible reports whether the flags, method, date and sizes of a local
// header look like those of one.
func plausible(b []byte) bool {
	flags, method := le16(b[6:]), le16(b[8:])
	date := le16(b[12:])
	month, day := date>>5&15, date&31
	switch {
	case flags&0xc780 != 0, !slices.Contains(knownMethods[:], method),
		date != 0 && (month < 1 || month > 12 || day < 1),
		method == 0 && flags&(FlagEncrypted|FlagDataDescriptor) == 0 && le32(b[18:]) != le32(b[22:]):
		return false
	}
	return true
}

// localFields parses a whole local header that localHead accepted.
func localFields(b []byte, found bool) (*local, bool) {
	nameEnd := localLen + int(le16(b[26:]))
	l := &local{head: b[:localLen], name: b[localLen:nameEnd:nameEnd], extra: b[nameEnd:],
		csize: uint64(le32(b[18:])), size: uint64(le32(b[22:]))}
	if found {
		if !textName(l.name, le16(b[6:])) {
			return nil, false
		}
		if _, err := filterExtra(l.extra, false); err != nil {
			return nil, false
		}
	}
	return l, zip64Fields(l.extra, &l.size, &l.csize, nil, nil)
}

// textName reports whether a name looks like one and not like other bytes.
func textName(name []byte, flags uint16) bool {
	return !slices.ContainsFunc(name, func(c byte) bool { return c < 0x20 || c == 0x7f }) &&
		(flags&FlagUTF8 == 0 || utf8.Valid(name))
}

// swallowed reports whether the name or extra field length of the header at at
// is damaged: the name and extra field are not what they should be, and either
// hold the start of another local header or are longer than the limits allow.
// An entry is not made of such a header.
func (s *scanner) swallowed(at int64, l *local) (bool, error) {
	_, err := filterExtra(l.extra, false)
	if err == nil && textName(l.name, le16(l.head[6:])) {
		return false, nil
	}
	if core.CheckNameLength(s.r.cfg.limits, format, len(l.name)) != nil ||
		core.CheckName(s.r.cfg.limits, format, string(l.name)) != nil {
		return true, nil
	}
	_, inner, _, err := s.find(at+localLen, l.dataAt(at))
	return inner != nil, err
}

func (s *scanner) find(from, limit int64) (at int64, l *local, central int64, err error) {
	central = -1
	for from < limit {
		b, err := s.view(from, 4)
		if err != nil || len(b) < 4 {
			return 0, nil, central, err
		}
		b = b[:min(int64(len(b)), limit-from+3)]
		i := bytes.IndexByte(b[:len(b)-3], 'P')
		step := len(b) - 3
		if i >= 0 {
			step = i
		}
		if err := s.charge(int64(step)); err != nil {
			return 0, nil, central, err
		}
		from += int64(step)
		if i < 0 {
			continue
		}
		switch le32(b[i:]) {
		case sigLocal:
			if l, err := s.parse(from, true); l != nil || err != nil {
				return from, l, central, err
			}
		case sigCentral, sigEnd, sigEnd64:
			if central < 0 {
				central = from
			}
		}
		if err := s.charge(1); err != nil {
			return 0, nil, central, err
		}
		from++
	}
	return 0, nil, central, nil
}

// descriptorEnd looks for the data descriptor (APPNOTE 4.3.9) that ends the
// data starting at data: one whose compressed size is the distance to it. With
// a signature it stands alone; without one it must be followed by a record or
// the end of the input.
func (s *scanner) descriptorEnd(data int64, zip64 bool) (end int64, crc uint32, csize, size uint64, ok bool, err error) {
	widths := [2]int{4, 8}
	if zip64 {
		widths = [2]int{8, 4}
	}
	// match reads a descriptor's three fields against the distance to them.
	match := func(d []byte, width int, want int64) bool {
		crc = le32(d)
		if width == 8 {
			csize, size = le64(d[4:]), le64(d[12:])
		} else {
			csize, size = uint64(le32(d[4:])), uint64(le32(d[8:]))
		}
		return want >= 0 && csize == uint64(want)
	}
	// keep bytes stay in view behind the position, for descriptors before it.
	const keep = 24
	total := s.r.src.Size
	for pos := data; pos <= total; {
		from := max(data, pos-keep)
		b, err := s.view(from, int(pos-from)+24)
		if err != nil {
			return 0, 0, 0, 0, false, err
		}
		i := int(pos - from)
		if pos < total {
			// Go to the next position that could start a record.
			if j := bytes.IndexByte(b[i:], 'P'); j < 0 {
				pos = from + int64(len(b))
				continue
			} else if j > 0 {
				pos += int64(j)
				continue
			}
		}
		var sig uint32
		if len(b)-i >= 4 {
			sig = le32(b[i:])
		}
		if sig == sigDescriptor {
			for _, w := range widths {
				if n := 8 + 2*w; len(b)-i >= n && match(b[i+4:], w, pos-data) {
					return pos + int64(n), crc, csize, size, true, nil
				}
			}
		}
		if pos == total || sig == sigLocal || sig == sigCentral || sig == sigEnd || sig == sigEnd64 {
			for _, w := range widths {
				n := 4 + 2*w
				// With the signature in front it is a signed one, which says
				// that the data is four bytes earlier.
				if i >= n && match(b[i-n:], w, pos-int64(n)-data) && !(i >= n+4 && le32(b[i-n-4:]) == sigDescriptor) {
					return pos, crc, csize, size, true, nil
				}
			}
		}
		pos++
	}
	return 0, 0, 0, 0, false, nil
}

// entry makes the Entry a local header describes.
func (s *scanner) entry(off int64, l *local) (*Entry, error) {
	limits := s.r.cfg.limits
	if err := core.CheckEntries(limits, format, uint64(len(s.r.entries))+1); err != nil {
		return nil, err
	}
	if err := core.CheckNameLength(limits, format, len(l.name)); err != nil {
		return nil, err
	}
	e := &Entry{Offset: off, r: s.r}
	h := &e.Header
	h.ReaderVersion = le16(l.head[4:])
	h.Flags = le16(l.head[6:])
	h.Method = Method(le16(l.head[8:]))
	h.DOSTime = le16(l.head[10:])
	h.DOSDate = le16(l.head[12:])
	h.CRC32 = le32(l.head[14:])
	h.CompressedSize, h.Size = core.Clamp(l.csize), core.Clamp(l.size)
	h.RawName, h.Extra = l.name, l.extra
	h.Name = s.r.cfg.decodeText(h.RawName, h.Flags, h.Extra, extraUnicodePath)
	if err := core.CheckName(limits, format, h.Name); err != nil {
		return nil, err
	}
	h.setTimes()
	return e, nil
}

// counted is an unsure entry and the size counted for it.
type counted struct {
	e            *Entry
	data, end, n int64
}

// room checks that size more bytes of e are within the limits. If they are not,
// the unsure entries are first counted down to what their data really gives.
func (s *scanner) room(e *Entry, size int64) error {
	total := s.total
	err := core.AddSize(s.r.cfg.limits, format, e.Name, uint64(size), &total)
	if err == nil || len(s.unsure) == 0 {
		return err
	}
	for _, c := range s.unsure {
		n, _, merr := s.measure(c.e, c.data, c.end)
		if merr != nil {
			return merr
		}
		s.total -= c.n - min(c.n, n)
	}
	s.unsure = nil
	total = s.total
	return core.AddSize(s.r.cfg.limits, format, e.Name, uint64(size), &total)
}

// measure decodes the data of e, which starts at data and stops at end at the
// latest, and returns how much comes out: no more than e declares, and not much
// past MaxTotalSize. ok is false if the data cannot be read at all. Entries
// that are listed do not share data, so measuring them is linear in the input.
func (s *scanner) measure(e *Entry, data, end int64) (n int64, ok bool, err error) {
	probe := *e
	probe.st = storedOf(&e.Header)
	probe.st.data, probe.st.end = data, end
	k, method, cerr := probe.st.encryption(e.Name, e.Offset)
	if cerr != nil || k != nil && s.r.cfg.password == "" {
		return 0, false, nil
	}
	c, cerr := codecOf(e.Name, method)
	if cerr != nil {
		return 0, false, nil
	}
	content, cerr := probe.newContent(s.ctx, c, data)
	if cerr == nil {
		defer content.release()
		content.note, content.sum = nil, false
		maxTotal := core.Resolve(s.r.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
		buf := make([]byte, 32<<10)
		for cerr == nil && n <= maxTotal {
			var m int
			m, cerr = content.Read(buf)
			n += int64(m)
		}
	}
	switch {
	case cerr == nil, cerr == io.EOF, errors.Is(cerr, ErrFormat), errors.Is(cerr, ErrChecksum),
		errors.Is(cerr, ErrLimit), errors.Is(cerr, ErrUnsupported), errors.Is(cerr, ErrPassword):
		return n, true, nil
	}
	return 0, false, cerr
}

// list adds e, whose data starts at data, to the entries, its sizes now being
// final. It counts what the entry declares against the limits; if that does not
// fit, or the data is stored, what the data can really give.
func (s *scanner) list(e *Entry, data, end int64, cut, sure bool) error {
	n := e.Size
	if e.Method == Store && e.Flags&FlagEncrypted == 0 {
		n = min(n, e.CompressedSize, end-data)
	}
	if err := s.room(e, n); err != nil {
		if !errors.Is(err, ErrLimit) {
			return err
		}
		got, ok, err := s.measure(e, data, end)
		if err != nil {
			return err
		}
		// Of a sure entry that cannot be read, the header is believed.
		if ok || !sure {
			n = min(n, got)
		}
	}
	if err := core.AddSize(s.r.cfg.limits, format, e.Name, uint64(n), &s.total); err != nil {
		return err
	}
	if !sure {
		s.unsure = append(s.unsure, counted{e, data, end, n})
	}
	e.st = storedOf(&e.Header)
	e.st.end, e.st.cut = end, cut
	s.r.entries = append(s.r.entries, e)
	return nil
}

// intact reports whether the entry's data decodes and matches what the header
// says. ok is false if that cannot be told.
func (s *scanner) intact(e *Entry) (good, ok bool, err error) {
	probe := *e
	probe.st = storedOf(&e.Header)
	return probe.check(s.ctx, 0)
}

// sizesHold reports whether the sizes of a header can be what they are: a
// stored entry has one size, and if the header gives two, its data must match
// the CRC-32 over the compressed one for that to be believed.
func (s *scanner) sizesHold(e *Entry, data int64) (bool, error) {
	if e.Method != Store || e.Flags&FlagEncrypted != 0 || e.Size == e.CompressedSize {
		return true, nil
	}
	if err := s.charge(e.CompressedSize); err != nil {
		return false, err
	}
	sum := crc32.NewIEEE()
	_, err := io.Copy(sum, io.NewSectionReader(s.r.src.R, data, e.CompressedSize))
	return sum.Sum32() == e.CRC32, err
}

// expected reports whether something that can follow an entry is at pos.
func (s *scanner) expected(pos int64) (bool, error) {
	if pos == s.r.src.Size {
		return true, nil
	}
	b, err := s.view(pos, 4)
	if err != nil || len(b) < 4 {
		return false, err
	}
	switch le32(b) {
	case sigLocal, sigCentral, sigEnd, sigEnd64:
		return true, nil
	}
	return false, nil
}

func versionDamage(off int64, name string) Damage {
	return Damage{Kind: DamagedEntry, Offset: off, Length: localLen, Name: name,
		Err: formatError(name, off+4, "a version needed to extract that archives have")}
}

// cutHeader reports whether a local header at pos runs past the end.
func (s *scanner) cutHeader(pos int64) (bool, error) {
	b, err := s.view(pos, localLen)
	if err != nil || len(b) < localLen || le32(b) != sigLocal {
		return false, err
	}
	return localLen+int64(le16(b[26:]))+int64(le16(b[28:])) > s.r.src.Size-pos, nil
}

func (s *scanner) scan() error {
	total := s.r.src.Size
	log := &s.r.damage
	pos := int64(0) // where a header is expected
	lost := int64(-1)
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		l, err := s.parse(pos, false)
		if err != nil {
			return err
		}
		at := pos
		s.settled = pos
		if lost >= 0 {
			s.settled = lost
		}
		if l == nil {
			if next, ok, err := s.repair(pos); err != nil {
				return err
			} else if ok {
				lost, pos = -1, next
				continue
			}
			if b, err := s.view(pos, 4); err != nil {
				return err
			} else if len(b) >= 4 {
				if sig := le32(b); sig == sigCentral || sig == sigEnd || sig == sigEnd64 {
					return nil // the archive ends as it should
				}
			}
			cut, err := s.cutHeader(pos)
			if err != nil {
				return err
			}
			start := pos
			if lost >= 0 {
				start = lost
			}
			var central int64
			if at, l, central, err = s.find(pos, total); err != nil {
				return err
			}
			if l == nil {
				switch {
				case central > start:
					log.add(Damage{Kind: SkippedBytes, Offset: start, Length: central - start})
				case total-start < localLen || lost >= 0 || cut:
					log.add(Damage{Kind: Truncated, Offset: start, Length: total - start})
				default:
					log.add(Damage{Kind: SkippedBytes, Offset: start, Length: total - start})
					log.add(Damage{Kind: Truncated, Offset: total})
				}
				return nil
			}
			if at > start {
				log.add(Damage{Kind: SkippedBytes, Offset: start, Length: at - start})
			}
		}
		lost = -1
		s.settled = at

		if damaged, err := s.swallowed(at, l); err != nil {
			return err
		} else if damaged {
			if next, ok, err := s.repair(at); err != nil {
				return err
			} else if ok {
				pos = next
			} else {
				lost, pos = at, at+localLen
			}
			continue
		}

		e, err := s.entry(at, l)
		if err != nil {
			return err
		}
		data := l.dataAt(at)
		if e.ReaderVersion > maxVersion {
			log.add(versionDamage(at, e.Name))
		}

		if e.Flags&FlagDataDescriptor != 0 {
			zip64, _ := findExtra(e.Extra, extraZip64)
			end, crc, csize, size, ok, err := s.descriptorEnd(data, zip64 != nil)
			if err != nil {
				return err
			}
			if !ok {
				if next, ok, err := s.repair(at); err != nil {
					return err
				} else if ok {
					pos = next
					continue
				}
				// Where it ends cannot be told: look for what comes after.
				if err := s.charge(total - data); err != nil {
					return err
				}
				if next, ok, err := s.ownEnd(e, data); err != nil {
					return err
				} else if ok {
					pos = next
					continue
				}
				// From inside the header, in case its lengths are what is wrong.
				lost, pos = at, at+localLen
				continue
			}
			// A descriptor that has lost bytes reaches into the next header.
			if at, err := s.expected(end); err != nil {
				return err
			} else if !at {
				next, found, _, err := s.find(data+int64(csize), end)
				if err != nil {
					return err
				}
				if found != nil {
					end = next
				}
			}
			e.CRC32, e.CompressedSize, e.Size = crc, core.Clamp(csize), core.Clamp(size)
			short, err := s.checkSize(e, data)
			if err != nil {
				return err
			}
			// A descriptor that fits by chance does not outweigh the end of the
			// data itself.
			if short {
				if next, ok, err := s.ownEnd(e, data); err != nil {
					return err
				} else if ok {
					pos = next
					continue
				}
			}
			if err := s.list(e, data, end, false, true); err != nil {
				return err
			}
			pos = end
			continue
		}

		fits := e.CompressedSize <= total-data
		if fits {
			end := data + e.CompressedSize
			ok, err := s.expected(end)
			if err == nil && ok {
				ok, err = s.sizesHold(e, data)
			}
			if err != nil {
				return err
			}
			if ok {
				if err := s.list(e, data, end, false, true); err != nil {
					return err
				}
				pos = end
				continue
			}
		}
		// Nothing follows where the header says the data ends. Unless the data
		// proves good, its size may be what is wrong, so look inside it.
		limit := total
		if fits {
			limit = data + e.CompressedSize
			// Not to be decoded if it declares more than the limits allow.
			if err := s.room(e, e.Size); err == nil {
				if err := s.charge(e.CompressedSize); err != nil {
					return err
				}
				good, _, err := s.intact(e)
				if err != nil {
					return err
				}
				if good {
					if err := s.list(e, data, limit, false, true); err != nil {
						return err
					}
					pos = limit
					continue
				}
			} else if !errors.Is(err, ErrLimit) {
				return err
			}
		}
		if next, ok, err := s.repair(at); err != nil {
			return err
		} else if ok {
			pos = next
			continue
		}
		next, found, _, err := s.find(at+localLen, limit)
		if err != nil {
			return err
		}
		switch {
		case found != nil && next < data:
			// The header reaches into the next one: there is no entry here.
			log.add(Damage{Kind: SkippedBytes, Offset: at, Length: next - at})
			pos = next
		case found != nil:
			if err := s.list(e, data, next, true, false); err != nil {
				return err
			}
			log.entry(Damage{Kind: DamagedEntry, Offset: at, Length: next - at, Name: e.Name,
				Err: formatError(e.Name, at, "a compressed size that ends before the next entry")})
			pos = next
		case fits:
			if err := s.list(e, data, limit, false, false); err != nil {
				return err
			}
			pos = limit
		default:
			if err := s.list(e, data, total, true, false); err != nil {
				return err
			}
			log.entry(Damage{Kind: Truncated, Offset: at, Length: total - at, Name: e.Name,
				Err: &FormatError{Format: format, Entry: e.Name, Offset: total, Expected: "entry data", Err: io.ErrUnexpectedEOF}})
			return nil
		}
	}
}
