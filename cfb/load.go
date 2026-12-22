package cfb

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"unicode/utf16"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	signature = "\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"

	headerSize     = 512
	headerDIFAT    = 109 // FAT sector numbers held by the header
	miniSectorSize = 64
	miniCutoff     = 4096
	dirEntrySize   = 128

	maxRegularSector = 0xFFFFFFFA // [MS-CFB] 2.1
	endOfChain       = 0xFFFFFFFE
)

// Offsets of header fields ([MS-CFB] 2.2), also used to say where an error is.
const (
	offMinorVersion     = 24
	offMajorVersion     = 26
	offByteOrder        = 28
	offSectorShift      = 30
	offMiniSectorShift  = 32
	offDirectorySectors = 40
	offFATSectors       = 44
	offFirstDirectory   = 48
	offTransaction      = 52
	offMiniCutoff       = 56
	offFirstMiniFAT     = 60
	offMiniFATSectors   = 64
	offFirstDIFAT       = 68
	offDIFATSectors     = 72
	offDIFAT            = 76
)

// Offsets of directory entry fields ([MS-CFB] 2.6.1).
const (
	dirNameLength = 64
	dirType       = 66
	dirColor      = 67
	dirLeft       = 68
	dirRight      = 72
	dirChild      = 76
	dirCLSID      = 80
	dirStateBits  = 96
	dirCreated    = 100
	dirModified   = 108
	dirStart      = 116
	dirSize       = 120
)

func formatError(off int64, expected string) error {
	return &FormatError{Format: format, Offset: off, Expected: expected}
}

// bitset records which sectors are taken. It grows with the highest one.
type bitset []uint64

// claim marks i and reports whether it was free.
func (b *bitset) claim(i uint32) bool {
	w, bit := int(i/64), uint64(1)<<(i%64)
	if w >= len(*b) {
		*b = append(*b, make([]uint64, w+1-len(*b))...)
	}
	if (*b)[w]&bit != 0 {
		return false
	}
	(*b)[w] |= bit
	return true
}

// loader holds what is only needed while a Reader is made.
type loader struct {
	*Reader
	ctx     context.Context
	sectors int64 // whole sectors in the input, the header's not counted
	used    bitset
	steps   int

	fatAt        []uint32 // where each FAT sector is
	miniFATChain []uint32
	miniSize     int64
	miniUsed     bitset

	dirChain []uint32
	dir      []byte
	scratch  []uint32 // the chain being checked
}

// poll returns the context's error, asking it only now and then.
func (l *loader) poll() error {
	l.steps++
	if l.steps&255 == 1 {
		return l.ctx.Err()
	}
	return nil
}

func (r *Reader) load(ctx context.Context, c *readerConfig) error {
	l := &loader{Reader: r, ctx: ctx}
	difat, err := l.readHeader()
	if err != nil {
		return err
	}
	if err := l.readFAT(difat); err != nil {
		return err
	}
	if err := l.readDirectory(c.maxEntries); err != nil {
		return err
	}
	if err := l.readMiniFAT(); err != nil {
		return err
	}
	return l.readTree(c.limits)
}

// readHeader checks the header and returns the FAT sector numbers it holds.
func (l *loader) readHeader() ([]uint32, error) {
	var b [headerSize]byte
	if err := l.src.ReadFull(b[:len(signature)], 0, "compound file signature"); err != nil {
		return nil, err
	}
	if string(b[:len(signature)]) != signature {
		return nil, formatError(0, "compound file signature")
	}
	if err := l.src.ReadFull(b[:], 0, "header"); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	h := &l.header
	copy(h.CLSID[:], b[8:])
	h.MinorVersion = le.Uint16(b[offMinorVersion:])
	h.MajorVersion = le.Uint16(b[offMajorVersion:])
	if h.MajorVersion != 3 && h.MajorVersion != 4 {
		return nil, formatError(offMajorVersion, "major version 3 or 4")
	}
	if le.Uint16(b[offByteOrder:]) != 0xFFFE {
		return nil, formatError(offByteOrder, "byte order mark 0xFFFE")
	}
	shift := uint16(9)
	if h.MajorVersion == 4 {
		shift = 12
	}
	if le.Uint16(b[offSectorShift:]) != shift {
		return nil, formatError(offSectorShift, "sector shift 9 in version 3, 12 in version 4")
	}
	if le.Uint16(b[offMiniSectorShift:]) != 6 {
		return nil, formatError(offMiniSectorShift, "mini sector shift 6")
	}
	h.SectorSize = 1 << shift
	h.MiniSectorSize = miniSectorSize
	h.DirectorySectors = le.Uint32(b[offDirectorySectors:])
	h.FATSectors = le.Uint32(b[offFATSectors:])
	h.FirstDirectorySector = le.Uint32(b[offFirstDirectory:])
	h.TransactionSignature = le.Uint32(b[offTransaction:])
	h.MiniStreamCutoff = le.Uint32(b[offMiniCutoff:])
	if h.MiniStreamCutoff != miniCutoff {
		return nil, formatError(offMiniCutoff, "mini stream cutoff 4096")
	}
	h.FirstMiniFATSector = le.Uint32(b[offFirstMiniFAT:])
	h.MiniFATSectors = le.Uint32(b[offMiniFATSectors:])
	h.FirstDIFATSector = le.Uint32(b[offFirstDIFAT:])
	h.DIFATSectors = le.Uint32(b[offDIFATSectors:])
	for i := range h.DIFAT {
		h.DIFAT[i] = le.Uint32(b[offDIFAT+4*i:])
	}

	l.sectorSize = int64(h.SectorSize)
	l.sectors = max(l.src.Size/l.sectorSize-1, 0)
	if int64(h.FATSectors) > l.sectors {
		return nil, formatError(offFATSectors, "no more FAT sectors than the file has sectors")
	}
	if int64(h.DIFATSectors) > l.sectors {
		return nil, formatError(offDIFATSectors, "no more DIFAT sectors than the file has sectors")
	}
	if int64(h.MiniFATSectors) > l.sectors {
		return nil, formatError(offMiniFATSectors, "no more mini FAT sectors than the file has sectors")
	}
	return h.DIFAT[:min(h.FATSectors, headerDIFAT)], nil
}

// takeSector checks that s, named at the input offset at, is a sector of the
// file that nothing else uses, and takes it.
func (l *loader) takeSector(s uint32, at int64) error {
	if s > maxRegularSector || int64(s) >= l.sectors {
		return formatError(at, "a sector inside the file")
	}
	if !l.used.claim(s) {
		return formatError(at, "a sector that nothing else uses")
	}
	return l.poll()
}

// appendTable reads a sector of 32-bit entries onto table.
func (l *loader) appendTable(table []uint32, buf []byte, sector uint32, what string) ([]uint32, error) {
	if err := l.src.ReadFull(buf, l.offset(sector), what); err != nil {
		return table, err
	}
	for i := 0; i+4 <= len(buf); i += 4 {
		table = append(table, binary.LittleEndian.Uint32(buf[i:]))
	}
	return table, nil
}

// readFAT follows the DIFAT ([MS-CFB] 2.5) to the FAT sectors and reads them.
func (l *loader) readFAT(inHeader []uint32) error {
	h := &l.header
	buf := make([]byte, l.sectorSize)
	perSector := len(buf)/4 - 1 // the last entry of a DIFAT sector links to the next
	want := int(h.FATSectors)
	at := slices.Clone(inHeader)

	var difat []uint32
	next, nextAt := h.FirstDIFATSector, int64(offFirstDIFAT)
	var link []uint32
	for range h.DIFATSectors {
		if err := l.takeSector(next, nextAt); err != nil {
			return err
		}
		var err error
		if link, err = l.appendTable(link[:0], buf, next, "DIFAT sector"); err != nil {
			return err
		}
		difat = append(difat, next)
		at = append(at, link[:min(perSector, want-len(at))]...)
		nextAt = l.offset(next) + int64(perSector)*4
		next = link[perSector]
	}
	if next != endOfChain {
		return formatError(nextAt, "the end of the DIFAT chain")
	}
	if len(at) < want {
		return formatError(offDIFATSectors, "a DIFAT that lists every FAT sector")
	}

	var table []uint32
	for i, s := range at {
		entryAt := int64(offDIFAT + 4*i)
		if i >= headerDIFAT {
			j := i - headerDIFAT
			entryAt = l.offset(difat[j/perSector]) + int64(j%perSector)*4
		}
		if err := l.takeSector(s, entryAt); err != nil {
			return err
		}
		var err error
		if table, err = l.appendTable(table, buf, s, "FAT sector"); err != nil {
			return err
		}
	}
	l.fatAt, l.fat = at, table
	return nil
}

// entryOffset is where the table entry for i is, the table being held in the
// given sectors.
func (l *loader) entryOffset(sectors []uint32, i uint32) int64 {
	per := uint32(l.sectorSize / 4)
	return l.offset(sectors[i/per]) + int64(i%per)*4
}

// chain follows the FAT from start, which the input names at offset at, to the
// end of the chain, taking every sector and appending it to to.
func (l *loader) chain(to []uint32, start uint32, at int64) ([]uint32, error) {
	for s := start; s != endOfChain; {
		if int64(s) >= int64(len(l.fat)) {
			return to, formatError(at, "a sector the FAT covers, or the end of the chain")
		}
		if err := l.takeSector(s, at); err != nil {
			return to, err
		}
		to = append(to, s)
		at = l.entryOffset(l.fatAt, s)
		s = l.fat[s]
	}
	return to, nil
}

// miniChain is chain for the mini FAT: it returns the number of mini sectors,
// each of which must lie inside the mini stream.
func (l *loader) miniChain(start uint32, at int64) (n int64, err error) {
	for s := start; s != endOfChain; n++ {
		if int64(s) >= int64(len(l.miniFAT)) || (int64(s)+1)*miniSectorSize > l.miniSize {
			return n, formatError(at, "a mini sector inside the mini stream, or the end of the chain")
		}
		if !l.miniUsed.claim(s) {
			return n, formatError(at, "a mini sector that no other stream uses")
		}
		if err := l.poll(); err != nil {
			return n, err
		}
		at = l.entryOffset(l.miniFATChain, s)
		s = l.miniFAT[s]
	}
	return n, nil
}

// readDirectory reads the directory's sectors and checks every entry in use.
func (l *loader) readDirectory(maxEntries int) error {
	bound := core.Resolve(int64(maxEntries), DefaultMaxDirectoryEntries)
	perSector := l.sectorSize / dirEntrySize
	// One sector at a time, so that the bound holds before the chain is long.
	s, at := l.header.FirstDirectorySector, int64(offFirstDirectory)
	for s != endOfChain {
		if int64(s) >= int64(len(l.fat)) {
			return formatError(at, "a sector the FAT covers, or the end of the chain")
		}
		if err := l.takeSector(s, at); err != nil {
			return err
		}
		if n := int64(len(l.dirChain)+1) * perSector; n > bound {
			return &LimitError{Format: format, Limit: "MaxDirectoryEntries", Max: bound, Value: n}
		}
		l.dirChain = append(l.dirChain, s)
		l.dir = slices.Grow(l.dir, int(l.sectorSize))
		sector := l.dir[len(l.dir) : len(l.dir)+int(l.sectorSize)]
		if err := l.src.ReadFull(sector, l.offset(s), "directory sector"); err != nil {
			return err
		}
		l.dir = l.dir[:len(l.dir)+len(sector)]
		at = l.entryOffset(l.fatAt, s)
		s = l.fat[s]
	}
	if len(l.dir) == 0 {
		return formatError(offFirstDirectory, "a directory")
	}
	for id := range uint32(len(l.dir) / dirEntrySize) {
		if err := l.checkEntry(id); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) slot(id uint32) []byte {
	return l.dir[int(id)*dirEntrySize:][:dirEntrySize]
}

// fieldOffset is where a field of directory entry id is in the input.
func (l *loader) fieldOffset(id uint32, field int) int64 {
	per := uint32(l.sectorSize / dirEntrySize)
	return l.offset(l.dirChain[id/per]) + int64(id%per)*dirEntrySize + int64(field)
}

func (l *loader) checkEntry(id uint32) error {
	b := l.slot(id)
	t := EntryType(b[dirType])
	if id == 0 {
		if t != TypeRoot {
			return formatError(l.fieldOffset(id, dirType), "the root storage as the first entry")
		}
	} else {
		switch t {
		case 0:
			return nil // unused: nothing else in it matters
		case TypeStorage, TypeStream:
		default:
			return formatError(l.fieldOffset(id, dirType), "object type 0, 1 or 2")
		}
	}
	if b[dirColor] > 1 {
		return formatError(l.fieldOffset(id, dirColor), "color 0 or 1")
	}
	// The length counts the bytes of the name and of its terminating null.
	n := int(binary.LittleEndian.Uint16(b[dirNameLength:]))
	if n&1 != 0 || n < 2 || n > 64 || n == 2 && id != 0 {
		return formatError(l.fieldOffset(id, dirNameLength), "an even name length from 4 to 64")
	}
	for i := 0; i < n; i += 2 {
		if null := binary.LittleEndian.Uint16(b[i:]) == 0; null != (i == n-2) {
			return formatError(l.fieldOffset(id, i), "a name ending in its only null")
		}
	}
	return nil
}

// streamSize is the stream size field. A version 3 file only defines the low
// half: [MS-CFB] 2.6.1 notes that older writers left the rest uninitialized.
func (l *loader) streamSize(id uint32) (uint64, error) {
	n := binary.LittleEndian.Uint64(l.slot(id)[dirSize:])
	if l.header.MajorVersion == 3 {
		n &= math.MaxUint32
	}
	if n > math.MaxInt64 {
		return 0, formatError(l.fieldOffset(id, dirSize), "a size below 2^63")
	}
	return n, nil
}

// readMiniFAT reads the mini FAT and finds the sectors of the mini stream
// ([MS-CFB] 2.4).
func (l *loader) readMiniFAT() error {
	h := &l.header
	var err error
	if l.miniFATChain, err = l.chain(nil, h.FirstMiniFATSector, offFirstMiniFAT); err != nil {
		return err
	}
	if len(l.miniFATChain) != int(h.MiniFATSectors) {
		return formatError(offMiniFATSectors, "a mini FAT chain of the declared length")
	}
	buf := make([]byte, l.sectorSize)
	for _, s := range l.miniFATChain {
		if l.miniFAT, err = l.appendTable(l.miniFAT, buf, s, "mini FAT sector"); err != nil {
			return err
		}
	}

	size, err := l.streamSize(0)
	if err != nil || size == 0 {
		return err
	}
	l.miniSize = int64(size)
	start := binary.LittleEndian.Uint32(l.slot(0)[dirStart:])
	if l.miniStream, err = l.chain(nil, start, l.fieldOffset(0, dirStart)); err != nil {
		return err
	}
	if int64(len(l.miniStream)) < sectorsFor(l.miniSize, l.sectorSize) {
		return formatError(l.fieldOffset(0, dirSize), "a mini stream chain as long as its size")
	}
	return nil
}

func sectorsFor(size, unit int64) int64 {
	n := size / unit
	if size%unit != 0 {
		n++
	}
	return n
}

// newEntry decodes directory entry id.
func (l *loader) newEntry(id uint32) *Entry {
	b := l.slot(id)
	le := binary.LittleEndian
	raw := make([]uint16, max(int(le.Uint16(b[dirNameLength:]))/2-1, 0))
	for i := range raw {
		raw[i] = le.Uint16(b[2*i:])
	}
	e := &Entry{
		Name:             string(utf16.Decode(raw)),
		RawName:          slices.Clone(raw),
		Type:             EntryType(b[dirType]),
		StateBits:        le.Uint32(b[dirStateBits:]),
		CreatedFileTime:  le.Uint64(b[dirCreated:]),
		ModifiedFileTime: le.Uint64(b[dirModified:]),
		ID:               id,
		LeftID:           le.Uint32(b[dirLeft:]),
		RightID:          le.Uint32(b[dirRight:]),
		ChildID:          le.Uint32(b[dirChild:]),
		Color:            Color(b[dirColor]),
		StartSector:      le.Uint32(b[dirStart:]),
		r:                l.Reader,
		raw:              raw,
	}
	e.typ, e.first = e.Type, e.StartSector
	copy(e.CLSID[:], b[dirCLSID:])
	e.Created, e.Modified = timeOf(e.CreatedFileTime), timeOf(e.ModifiedFileTime)
	return e
}

// siblings returns, in tree order, the IDs in the sibling tree of a storage
// whose child field, at offset at, is top. seen holds every ID already in the
// tree, so no entry is reached twice.
func (l *loader) siblings(ids []uint32, top uint32, at int64, seen []bool, count *uint64, limits Limits) ([]uint32, error) {
	var stack []uint32
	for id := top; ; {
		for id != NoStream {
			if int64(id) >= int64(len(seen)) {
				return ids, formatError(at, "a directory entry ID inside the directory")
			}
			if t := EntryType(l.slot(id)[dirType]); t != TypeStorage && t != TypeStream {
				return ids, formatError(at, "the ID of a storage or stream")
			}
			if seen[id] {
				return ids, formatError(at, "an entry that is in the tree only once")
			}
			seen[id] = true
			*count++
			if err := core.CheckEntries(limits, format, *count); err != nil {
				return ids, err
			}
			if err := l.poll(); err != nil {
				return ids, err
			}
			stack = append(stack, id)
			at = l.fieldOffset(id, dirLeft)
			id = binary.LittleEndian.Uint32(l.slot(id)[dirLeft:])
		}
		if len(stack) == 0 {
			return ids, nil
		}
		id = stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		ids = append(ids, id)
		at = l.fieldOffset(id, dirRight)
		id = binary.LittleEndian.Uint32(l.slot(id)[dirRight:])
	}
}

// readTree builds the entries reachable from the root and checks their names,
// the limits and every stream's chain. Entries no storage reaches are left out
// of it; Unreachable lists them.
func (l *loader) readTree(limits Limits) error {
	seen := make([]bool, len(l.dir)/dirEntrySize)
	seen[0] = true
	l.root = l.newEntry(0)

	type storage struct {
		e             *Entry
		pathLen, deep int
	}
	queue := []storage{{e: l.root}}
	var count uint64
	var total int64
	var ids []uint32
	for i := 0; i < len(queue); i++ {
		s := queue[i]
		var err error
		ids, err = l.siblings(ids[:0], s.e.ChildID, l.fieldOffset(s.e.ID, dirChild), seen, &count, limits)
		if err != nil {
			return err
		}
		children := make([]*Entry, 0, len(ids))
		for _, id := range ids {
			e := l.newEntry(id)
			e.parent = s.e
			if n := len(children); n > 0 {
				switch c := compareNames(children[n-1].raw, e.raw); {
				case c == 0:
					return formatError(l.fieldOffset(id, 0), "a name unique in its storage")
				case c > 0:
					return formatError(l.fieldOffset(id, 0), "siblings in name order")
				}
			}
			children = append(children, e)

			pathLen, deep := safeNameLen(e.raw), s.deep+1
			if s.e != l.root {
				pathLen += s.pathLen + 1
			}
			if err := core.CheckNameLength(limits, format, pathLen); err != nil {
				return err
			}
			if err := core.CheckDepth(limits, format, e.Name, deep); err != nil {
				return err
			}
			if e.typ == TypeStorage {
				queue = append(queue, storage{e, pathLen, deep})
				continue
			}
			if err := l.readStreamEntry(e, limits, &total); err != nil {
				return err
			}
		}
		s.e.children = children
	}
	return l.readUnreachable(seen, limits, &total)
}

// readUnreachable lists the entries in use that the tree did not reach, without
// following their links. What is wrong with one is kept for its Open: the file
// reads all the same. Their chains are taken after those of the tree, so they
// cannot take anything from it.
func (l *loader) readUnreachable(seen []bool, limits Limits, total *int64) error {
	for id := range uint32(len(seen)) {
		if seen[id] || l.slot(id)[dirType] == 0 {
			continue
		}
		if err := l.poll(); err != nil {
			return err
		}
		e := l.newEntry(id)
		l.unreachable = append(l.unreachable, e)
		if e.typ != TypeStream {
			continue
		}
		if err := l.readStreamEntry(e, limits, total); err != nil {
			if !errors.Is(err, ErrFormat) && !errors.Is(err, ErrLimit) {
				return err
			}
			e.size, e.err = 0, err
		}
	}
	return nil
}

// readStreamEntry checks a stream's size and chain.
func (l *loader) readStreamEntry(e *Entry, limits Limits, total *int64) error {
	if e.ChildID != NoStream {
		return formatError(l.fieldOffset(e.ID, dirChild), "no child on a stream")
	}
	size, err := l.streamSize(e.ID)
	if err != nil {
		return err
	}
	e.Size, e.size, e.DeclaredSize = int64(size), int64(size), int64(size)
	e.mini = e.size < miniCutoff
	if size == 0 {
		return nil // within any limit
	}
	at := l.fieldOffset(e.ID, dirStart)
	var have, want int64
	if e.mini {
		want = sectorsFor(e.size, miniSectorSize)
		have, err = l.miniChain(e.first, at)
	} else {
		want = sectorsFor(e.size, l.sectorSize)
		l.scratch, err = l.chain(l.scratch[:0], e.first, at)
		have = int64(len(l.scratch))
	}
	if err != nil {
		return err
	}
	if have < want {
		return formatError(l.fieldOffset(e.ID, dirSize), "a chain as long as the stream's size")
	}
	// The limits come last: a size no chain backs is damage, not a large file.
	// Nothing has been allocated for it, and following a chain is bounded by
	// the input.
	return core.AddSize(limits, format, e.Name, size, total)
}
