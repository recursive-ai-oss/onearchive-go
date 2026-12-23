package zip

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"slices"
)

// What recovery does with an entry whose local header or data descriptor is
// damaged while its data is not.

// extraEnds lists the lengths an extra field starting at base can have: none,
// and up to the end of each block in turn (APPNOTE 4.5.1). A damaged length is
// replaced only by one of these.
func extraEnds(src io.ReaderAt, base, size int64) ([]int, error) {
	ends := []int{0}
	var b [4]byte
	for x := 0; len(ends) < 64 && base+int64(x)+4 <= size; {
		if _, err := src.ReadAt(b[:], base+int64(x)); err != nil && err != io.EOF {
			return nil, err
		}
		x += 4 + int(le16(b[2:]))
		if x > max16 || base+int64(x) > size {
			break
		}
		ends = append(ends, x)
	}
	return ends, nil
}

// check decodes the entry as if its data started at data. ok is false if
// whether it is intact cannot be told.
func (e *Entry) check(ctx context.Context, data int64) (good, ok bool, err error) {
	probe := *e
	probe.st.data, probe.st.end, probe.st.cut = data, e.r.src.Size, false
	c, _, perr := probe.prepare(ctx)
	if perr == nil {
		var content content
		if content, perr = probe.newContent(ctx, c, data); perr == nil {
			content.note = nil
			content.sum = probe.st.aes.version != 2
			_, perr = io.Copy(io.Discard, &content)
			content.release()
		}
	}
	switch {
	case perr == nil:
		return true, true, nil
	case errors.Is(perr, ErrFormat), errors.Is(perr, ErrChecksum):
		return false, true, nil
	case errors.Is(perr, ErrUnsupported), errors.Is(perr, ErrLimit), errors.Is(perr, ErrPassword):
		return false, false, nil
	}
	return false, false, perr
}

// lands reports whether the data of an entry of the directory, starting at
// data, stops where an entry can: at the next one, or with room for the data
// descriptor between them.
func (e *Entry) lands(data int64) bool {
	rest := e.st.end - data - e.st.csize
	if e.st.flags&FlagDataDescriptor == 0 {
		return rest == 0
	}
	if rest != 12 && rest != 16 && rest != 20 && rest != 24 {
		return false
	}
	var b [4]byte
	if e.r.src.ReadFull(b[:], data+e.st.csize, "a data descriptor") != nil {
		return false
	}
	return le32(b[:]) == sigDescriptor || le32(b[:]) == e.st.crc
}

// relocate finds the data of an entry of the directory whose local header gives
// an extra field length that leads elsewhere. It takes another length only if
// the data there ends where it should and matches the directory, or if that
// cannot be told.
func (e *Entry) relocate(ctx context.Context) (int64, bool) {
	head := make([]byte, localLen+len(e.st.name))
	if e.r.src.ReadFull(head, e.Offset, "a local file header") != nil || le32(head) != sigLocal ||
		!bytes.Equal(head[localLen:], e.st.name) {
		return 0, false
	}
	base := e.Offset + int64(len(head))
	ends, err := extraEnds(e.r.src.R, base, e.r.src.Size)
	if err != nil {
		return 0, false
	}
	for _, x := range ends {
		data := base + int64(x)
		if x == int(le16(head[28:])) || !e.lands(data) {
			continue
		}
		good, ok, err := e.check(ctx, data)
		if err != nil {
			return 0, false
		}
		if good || !ok {
			e.r.damage.entry(headerDamage(e, data, good))
			return data, true
		}
	}
	return 0, false
}

func headerDamage(e *Entry, data int64, checked bool) Damage {
	expected := "an extra field length that agrees with the data"
	if !checked {
		expected += "; the data could not be checked"
	}
	return Damage{Kind: DamagedEntry, Offset: e.Offset, Length: data - e.Offset, Name: e.Name,
		Err: formatError(e.Name, e.Offset+28, expected)}
}

// repair lists the entry at off, where a header is expected, if it makes sense
// only with another extra field length than it states, or with a version needed
// that no archive has. next is where the entry ends.
func (s *scanner) repair(off int64) (next int64, ok bool, err error) {
	src := s.r.src
	b, err := s.view(off, localLen)
	if err != nil || len(b) < localLen || le32(b) != sigLocal || !plausible(b) {
		return 0, false, err
	}
	nameLen, stated := int(le16(b[26:])), int(le16(b[28:]))
	base := off + localLen + int64(nameLen)
	if nameLen == 0 || base > src.Size {
		return 0, false, nil
	}
	if b, err = s.view(off, localLen+nameLen); err != nil {
		return 0, false, err
	}
	head := bytes.Clone(b[:localLen+nameLen])
	name := head[localLen:]
	if !textName(name, le16(head[6:])) {
		return 0, false, nil
	}
	ends, err := extraEnds(src.R, base, src.Size)
	if err != nil {
		return 0, false, err
	}
	// with reads the header as if its extra field were x long.
	with := func(x int) (*local, error) {
		if err := s.charge(int64(x)); err != nil {
			return nil, err
		}
		extra := make([]byte, x)
		if err := src.ReadFull(extra, base, "a local extra field"); err != nil {
			return nil, err
		}
		l := &local{head: head[:localLen], name: name, extra: extra,
			csize: uint64(le32(head[18:])), size: uint64(le32(head[22:]))}
		if !zip64Fields(extra, &l.size, &l.csize, nil, nil) {
			return nil, nil
		}
		return l, nil
	}
	// try lists the entry with the extra field x long, its data ending at end
	// and what follows it at next, if the data matches.
	try := func(x int, l *local, crc uint32, csize, size uint64, next int64) (bool, error) {
		e, err := s.entry(off, l)
		if err != nil {
			return false, err
		}
		e.CRC32, e.CompressedSize, e.Size = crc, int64(csize), int64(size)
		data := base + int64(x)
		if !s.affords(e, e.CompressedSize) {
			return false, nil
		}
		if err := s.charge(e.CompressedSize); err != nil {
			return false, err
		}
		e.st = storedOf(&e.Header)
		good, known, err := e.check(s.ctx, data)
		if err != nil || known && !good {
			s.wasted(e, e.CompressedSize)
			return false, err
		}
		if err := s.list(e, data, next, false, true); err != nil {
			return false, err
		}
		e.st.data = data
		s.r.damage.add(headerDamage(e, data, good))
		return true, nil
	}

	if le16(head[6:])&FlagDataDescriptor == 0 {
		// Without ZIP64 the extra field has no say in where the data ends, so
		// it is read only for a length that leads somewhere.
		zip64 := le32(head[18:]) == max32 || le32(head[22:]) == max32
		for _, x := range ends {
			data := base + int64(x)
			if x == stated && le16(head[4:]) <= maxVersion {
				continue
			}
			if !zip64 {
				csize := int64(le32(head[18:]))
				if csize > src.Size-data {
					continue
				}
				if at, err := s.expected(data + csize); err != nil || !at {
					if err != nil {
						return 0, false, err
					}
					continue
				}
			}
			l, err := with(x)
			if err != nil {
				return 0, false, err
			}
			if l == nil || l.csize > uint64(src.Size-data) {
				continue
			}
			end := data + int64(l.csize)
			if at, err := s.expected(end); err != nil || !at {
				if err != nil {
					return 0, false, err
				}
				continue
			}
			ok, err := try(x, l, le32(head[14:]), l.csize, l.size, end)
			if ok || err != nil {
				return end, ok, err
			}
		}
		return 0, false, nil
	}

	// The sizes are in the descriptor: find one whose compressed size leads
	// back to where an extra field can end.
	if err := s.indexUntil(-1); err != nil {
		return 0, false, err
	}
	type candidate struct {
		x int
		descriptor
	}
	var list []candidate
	for _, x := range ends {
		for _, d := range s.descriptors.byStart[base+int64(x)] {
			if d.signed {
				list = append(list, candidate{x, d})
			}
		}
	}
	slices.SortStableFunc(list, func(a, b candidate) int { return cmp.Compare(a.at, b.at) })
	for _, c := range list {
		l, err := with(c.x)
		if err != nil {
			return 0, false, err
		}
		if l == nil {
			continue
		}
		csize := c.end - int64(8+2*c.width) - base - int64(c.x)
		ok, err := try(c.x, l, c.crc, uint64(csize), c.size, c.end)
		if ok || err != nil {
			return c.end, ok, err
		}
	}
	return 0, false, nil
}

// decoded is what reading compressed data to its own end gave.
type decoded struct {
	used, size int64  // compressed and expanded bytes
	sum        uint32 // CRC-32
	read       int64  // input taken, which may be past the end
}

// decode reads the data of e, which starts at data, until it ends by itself. ok
// is false if it does not do that: it is stored, encrypted, of a method that
// cannot be decoded, or damaged. The error is a limit, or the input's.
func (s *scanner) decode(e *Entry, data int64) (out decoded, ok bool, err error) {
	src := s.r.src
	st := storedOf(&e.Header)
	k, method, cerr := st.encryption(e.Name, e.Offset)
	if cerr != nil || k != nil || method == Store {
		return out, false, nil
	}
	c, cerr := codecOf(e.Name, method)
	if cerr != nil || c == nil {
		return out, false, nil
	}
	in := &counting{r: io.NewSectionReader(src.R, data, src.Size-data)}
	dec := c.open(in, decodeInfo{limits: s.r.cfg.limits, size: -1, flags: e.Flags, trailing: true})
	defer dec.release()
	if s.decodeBuf == nil {
		s.decodeBuf = make([]byte, 32<<10)
	}
	buf := s.decodeBuf
	for {
		if err := s.ctx.Err(); err != nil {
			return out, false, err
		}
		n, err := dec.Read(buf)
		out.size += int64(n)
		out.sum = crc32.Update(out.sum, crc32.IEEETable, buf[:n])
		out.read = in.n
		if err := s.room(e, out.size); err != nil {
			return out, false, err
		}
		if err == io.EOF {
			out.used = dec.consumed()
			return out, out.used >= 0, nil
		}
		if err != nil {
			return out, false, in.err
		}
	}
}

// checkSize corrects the uncompressed size a data descriptor gives for e when
// the data matches its CRC-32 and is of another size. Data that does not match
// is left to fail when it is read. short reports compressed data that ends
// before the compressed size the descriptor gives, which puts that in doubt.
func (s *scanner) checkSize(e *Entry, data int64) (short bool, err error) {
	var n int64
	if e.Method == Store {
		if e.Flags&FlagEncrypted != 0 || e.Size == e.CompressedSize {
			return false, nil
		}
		sum := crc32.NewIEEE()
		if _, err := io.Copy(sum, io.NewSectionReader(s.r.src.R, data, e.CompressedSize)); err != nil {
			return false, err
		}
		if sum.Sum32() != e.CRC32 {
			return false, nil
		}
		n = e.CompressedSize
	} else {
		got, ok, err := s.decode(e, data)
		if errors.Is(err, ErrLimit) {
			return false, nil // what is declared is checked when the entry is listed
		}
		if err != nil || !ok || got.used != e.CompressedSize || got.sum != e.CRC32 || got.size == e.Size {
			return ok && got.used < e.CompressedSize, err
		}
		n = got.size
	}
	e.Size = n
	s.r.damage.add(Damage{Kind: DamagedEntry, Offset: e.Offset, Length: data + e.CompressedSize - e.Offset, Name: e.Name,
		Err: formatError(e.Name, data+e.CompressedSize, "a data descriptor with the size of the data")})
	return false, nil
}

// ownEnd lists an entry whose data descriptor cannot be found but whose
// compressed data says where it ends. next is where to carry on.
func (s *scanner) ownEnd(e *Entry, data int64) (next int64, ok bool, err error) {
	if e.Method == Store && e.Flags&FlagEncrypted == 0 {
		return s.storedEnd(e, data)
	}
	src := s.r.src
	got, ok, err := s.decode(e, data)
	if err != nil {
		return 0, false, err
	}
	// An attempt that gives no entry counts against the budget, what it
	// produced at a fraction of its size.
	wasted := got.read + got.size/16
	if !ok {
		return 0, false, s.charge(wasted)
	}
	used, size, sum := got.used, got.size, got.sum
	end := data + used
	zip64, _ := findExtra(e.Extra, extraZip64)
	long := int64(16)
	if zip64 != nil {
		long = 24
	}
	d, err := s.view(end, 28)
	if err != nil {
		return 0, false, err
	}
	checked := len(d) >= 8 && le32(d) == sigDescriptor && le32(d[4:]) == sum ||
		len(d) >= 4 && le32(d) == sum
	next = end
	found := false
	for _, n := range [...]int64{long, long - 4, 40 - long, 36 - long} {
		if end+n > src.Size {
			continue
		}
		at, err := s.expected(end + n)
		if err != nil {
			return 0, false, err
		}
		if at {
			next, found = end+n, true
			break
		}
	}
	cut := src.Size-end < long
	if !found && !checked && !cut {
		// A descriptor that lost or gained bytes still ends close to the next
		// record. That is believed only of data with no header in it, which a
		// stream that runs on into the next entry would have.
		for n := int64(0); n <= long+4 && !found; n++ {
			if found, err = s.expected(end + n); err != nil {
				return 0, false, err
			}
			next = end + n
		}
		if found {
			_, inner, _, err := s.find(data, next)
			if err != nil {
				return 0, false, err
			}
			found = inner == nil
		}
	}
	switch {
	case cut:
		next = src.Size
	case !found && !checked:
		return 0, false, s.charge(wasted)
	}
	e.CRC32, e.CompressedSize, e.Size = sum, used, size
	if err := s.list(e, data, next, false, true); err != nil {
		return 0, false, err
	}
	damage := Damage{Kind: DamagedEntry, Offset: e.Offset, Length: next - e.Offset, Name: e.Name}
	if cut {
		damage.Kind = Truncated
	}
	expected := "a data descriptor"
	if !checked {
		expected += "; without it the CRC-32 cannot be checked"
	}
	damage.Err = &FormatError{Format: format, Entry: e.Name, Offset: end, Expected: expected}
	s.r.damage.add(damage)
	return next, true, nil
}

// storedEnd lists a stored entry whose data descriptor cannot be found. Stored
// data has no end of its own, but what is left of the descriptor, shortly before
// a record, may still hold the CRC-32 of the data up to it, or both its sizes.
// With the sizes alone the content cannot be checked.
//
// The CRC-32 depends on where the data starts, so each header is searched on
// its own. What is searched without success is taken from spare, which keeps
// the sum of the searches in step with the size of the input.
func (s *scanner) storedEnd(e *Entry, data int64) (next int64, ok bool, err error) {
	// A descriptor is at most 24 bytes, and may have gained some.
	const reach = 32
	total := s.r.src.Size
	var sum uint32
	done := data // sum is of the data up to here
	add := func(b []byte) { sum = crc32.Update(sum, crc32.IEEETable, b); done += int64(len(b)) }

	checked := true
	// try looks for the end of the data before the record at rec.
	try := func(rec int64) (bool, error) {
		for done < rec-reach {
			b, err := s.view(done, 1)
			if err != nil {
				return false, err
			}
			b = b[:min(int64(len(b)), rec-reach-done)]
			s.steps += int64(len(b))
			add(b)
		}
		from := done
		b, err := s.view(from, int(rec-from))
		if err != nil {
			return false, err
		}
		b = b[:rec-from]
		part := sum
		s.steps += int64(len(b) * len(b) / 2)
		for i := 0; i+4 <= len(b); i++ {
			n := from + int64(i) - data
			if n == 0 {
				part = crc32.Update(part, crc32.IEEETable, b[i:i+1])
				continue
			}
			// The descriptor may have lost bytes or gained some, so its fields are
			// taken wherever they now are.
			for at := i; at+4 <= len(b); at++ {
				if le32(b[at:]) == part {
					e.CRC32, e.CompressedSize, e.Size = part, n, n
					return true, nil
				}
			}
			for at := i + 4; at+8 <= len(b) && n <= max32; at++ {
				if le32(b[at:]) == uint32(n) && le32(b[at+4:]) == uint32(n) {
					e.CRC32, e.CompressedSize, e.Size = part, n, n
					checked = false
					return true, nil
				}
			}
			part = crc32.Update(part, crc32.IEEETable, b[i:i+1])
		}
		return false, nil
	}

	reached, spare := data, s.spare
	whole := false // the search went to the end of the input
	for from := data; spare > 0; {
		limit := from + min(total-from, spare)
		at, l, central, err := s.find(from, limit)
		if err != nil {
			return 0, false, err
		}
		records := [...]int64{central, -1}
		switch {
		case l != nil:
			records[1] = at
		case limit == total:
			records[1], whole = total, true
		}
		for _, rec := range records {
			if rec < 0 {
				continue
			}
			spare -= rec - reached
			reached = rec
			if ok, err = try(rec); err != nil {
				return 0, false, err
			}
			if !ok {
				continue
			}
			if err := s.list(e, data, rec, false, true); err != nil {
				return 0, false, err
			}
			expected := "a data descriptor"
			if !checked {
				expected += "; without it the CRC-32 cannot be checked"
			}
			s.r.damage.add(Damage{Kind: DamagedEntry, Offset: e.Offset, Length: rec - e.Offset, Name: e.Name,
				Err: formatError(e.Name, data+e.Size, expected)})
			return rec, true, nil
		}
		if l == nil {
			spare -= limit - reached
			break
		}
		from = at + 4
	}
	s.spare = max(spare, 0)
	if !whole && data < total && s.gaveUp == nil {
		most := storedSpare(total)
		s.gaveUp = &LimitError{Format: format, Entry: e.Name, Limit: "StoredSearch", Max: most, Value: most + 1}
		s.r.damage.add(Damage{Kind: SearchCut, Offset: e.Offset, Length: total - e.Offset, Err: s.gaveUp})
	}
	return 0, false, nil
}

// storedSpare is what storedEnd may search in an input of size bytes: a few
// passes over it.
func storedSpare(size int64) int64 {
	return 4*min(size, math.MaxInt64/8) + 64<<10
}

// counting counts what is read and keeps the input's own error.
type counting struct {
	r   io.Reader
	n   int64
	err error
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}
