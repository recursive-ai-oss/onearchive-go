package cfb

import (
	"context"
	"encoding/binary"
	"math"
	"slices"
	"strconv"
	"unicode/utf16"

	"recursiveai.org/go/onearchive/internal/core"
)

// DefaultMaxRecoveryBytes is the bound WithMaxRecoveryBytes replaces.
const DefaultMaxRecoveryBytes = 1 << 30

// WithRecovery makes the Reader get what it can from a file the strict checks
// refuse; what it repaired or lost is listed by Reader.Damage. A file that
// passes those checks is read exactly as without the option. It is off by
// default. Limits still apply, to the sizes that were recovered, and are never
// recovered from.
//
// Each sector belongs to the first structure that reaches it, in this order:
// the allocation tables, the directory, the mini FAT, the mini stream, then the
// streams in the order of Entry.All. A chain ends at a sector already taken, so
// chains cannot loop and the streams never add up to more than the file holds.
//
// A file without a header, without any usable FAT sector or without a
// directory is still refused. Damage inside a stream's bytes is not detected.
//
// In a recovered file names may repeat within a storage, and Child then finds
// one of them; Children and All list them all. A Writer refuses to copy such a
// storage.
func WithRecovery() ReaderOption {
	return func(c *readerConfig) { c.recovery = true }
}

// WithMaxRecoveryBytes bounds the bytes recovery examines while it looks for
// directory sectors that no chain leads to. Zero means
// DefaultMaxRecoveryBytes, a negative value no limit. Going over it is a
// LimitError, which comes with a Reader of what was found: see NewReader.
func WithMaxRecoveryBytes(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxRecovery = n }
}

// DamageKind classifies a Damage record.
type DamageKind uint8

// The kinds of damage.
const (
	// DamagedHeader: a header field is wrong or disagrees with the file.
	DamagedHeader DamageKind = iota + 1
	// Truncated: the input ends early.
	Truncated
	// DamagedTable: part of the FAT or DIFAT is unusable.
	DamagedTable
	// DamagedMiniStream: the mini FAT or the mini stream is incomplete.
	DamagedMiniStream
	// DamagedDirectory: the directory's sectors had to be searched for.
	DamagedDirectory
	// DamagedEntry: a directory entry was repaired or ignored.
	DamagedEntry
	// BadLink: a link of the directory tree was dropped, or siblings had to be
	// put in order.
	BadLink
	// OrphanedEntry: an entry no storage led to was attached to the root.
	OrphanedEntry
	// DamagedStream: a stream was cut short; Entry.DeclaredSize is what it
	// should have been.
	DamagedStream
	// SearchCut: the search for the directory stopped at WithMaxRecoveryBytes.
	// What lies from Offset on, Length bytes, was not all searched, so entries
	// may be missing. Err is the *LimitError.
	SearchCut
)

// String returns a short description of the kind.
func (k DamageKind) String() string {
	names := [...]string{"header", "truncated", "allocation table", "mini stream",
		"directory", "entry", "link", "orphan", "stream", "search cut short"}
	if k >= 1 && int(k) <= len(names) {
		return names[k-1]
	}
	return "unknown"
}

// Damage is one thing recovery found wrong.
type Damage struct {
	Kind   DamageKind
	Offset int64 // where in the file the wrong field or missing data is
	// Length is the number of bytes affected: of a field, of a table, or the
	// content a stream lost. It may be zero.
	Length int64
	Name   string // the name of the entry concerned; empty if none
	Entry  *Entry // that entry, if it is part of the tree; else nil
	Err    error  // what was wrong, a FormatError
}

// Damage lists what recovery found, in the order it was found. It is empty for
// a sound file and without WithRecovery. At most Limits.MaxEntries records are
// kept, and besides them the SearchCut record, always the last.
func (r *Reader) Damage() []Damage { return slices.Clone(r.damage) }

// recovery is the state of a lenient load.
type recovery struct {
	*loader
	maxRecords int64
	examined   int64
	maxBytes   int64
	cut        *LimitError // why the search stopped, if it did
	cutAt      int64       // the first byte not searched
	repaired   []bool      // by directory ID
	entries    []*Entry    // by directory ID, those in the tree
	notes      []deferred  // records naming an entry, by directory ID
	farthest   uint32      // the highest entry ID a link of the directory names
}

type deferred struct {
	at int // index in Reader.damage
	id uint32
}

// note records damage. off is clamped into the file.
func (rc *recovery) note(k DamageKind, off, length int64, expected string) {
	if int64(len(rc.damage)) >= rc.maxRecords {
		return
	}
	off = min(max(off, 0), rc.src.Size)
	rc.damage = append(rc.damage, Damage{Kind: k, Offset: off, Length: max(length, 0),
		Err: &FormatError{Format: format, Offset: off, Expected: expected}})
}

// noteEntry records damage to directory entry id.
func (rc *recovery) noteEntry(k DamageKind, id uint32, off, length int64, expected string) {
	n := len(rc.damage)
	rc.note(k, off, length, expected)
	if len(rc.damage) > n {
		b := rc.slot(id)
		var name []uint16
		for i := 0; i < dirNameLength; i += 2 {
			u := binary.LittleEndian.Uint16(b[i:])
			if u == 0 {
				break
			}
			name = append(name, u)
		}
		rc.damage[n].Name = NameFromUTF16(name)
		rc.notes = append(rc.notes, deferred{n, id})
	}
}

// recoverFile reads what it can. strict is why the strict load refused. cut is
// set when the search stopped at its limit and r holds what was found before;
// with err, r holds nothing of use.
func (r *Reader) recoverFile(ctx context.Context, c *readerConfig, strict error) (cut, err error) {
	rc := &recovery{
		loader:     &loader{Reader: r, ctx: ctx},
		maxRecords: max(core.Resolve(c.limits.MaxEntries, core.DefaultMaxEntries), 1),
		maxBytes:   core.Resolve(c.maxRecovery, DefaultMaxRecoveryBytes),
	}
	inHeader, err := rc.header()
	if err != nil {
		return nil, err
	}
	if err := rc.tables(inHeader); err != nil {
		return nil, err
	}
	if err := rc.directory(c.maxEntries); err != nil {
		return nil, err
	}
	if len(rc.dir) == 0 {
		// The search stopped before it came to a directory.
		rc.emptyRoot()
	} else if err := rc.contents(c.limits); err != nil {
		return nil, err
	}
	// What the strict checks refused may lie where recovery does not look,
	// such as a loop past the end of a stream's data.
	if len(r.damage) == 0 {
		rc.note(DamagedTable, 0, 0, "a structure that passes the strict checks")
		r.damage[0].Err = strict
	}
	for _, d := range rc.notes {
		if e := rc.entries[d.id]; e != nil {
			r.damage[d.at].Entry, r.damage[d.at].Name = e, e.Name
		}
	}
	if rc.cut == nil {
		return nil, nil
	}
	r.damage = append(r.damage, Damage{Kind: SearchCut, Offset: rc.cutAt,
		Length: max(rc.src.Size-rc.cutAt, 0), Err: rc.cut})
	return rc.cut, nil
}

// contents reads what the directory describes.
func (rc *recovery) contents(limits Limits) error {
	rc.entriesRepair()
	if err := rc.tree(limits); err != nil {
		return err
	}
	if err := rc.mini(); err != nil {
		return err
	}
	return rc.streams(limits)
}

// emptyRoot stands in for a root that was not found.
func (rc *recovery) emptyRoot() {
	le := binary.LittleEndian
	rc.dir = make([]byte, dirEntrySize)
	copy(rc.dir, rootEntryName)
	le.PutUint16(rc.dir[dirNameLength:], uint16(len(rootEntryName)))
	rc.dir[dirType], rc.dir[dirColor] = byte(TypeRoot), byte(ColorBlack)
	for _, f := range [...]int{dirLeft, dirRight, dirChild} {
		le.PutUint32(rc.dir[f:], NoStream)
	}
	le.PutUint32(rc.dir[dirStart:], endOfChain)
	rc.root = rc.newEntry(0)
}

// header reads the header, replacing what the version fixes and distrusting the
// counts, and returns the FAT sector numbers it holds.
func (rc *recovery) header() ([]uint32, error) {
	var b [headerSize]byte
	if err := rc.src.ReadFull(b[:], 0, "header"); err != nil {
		return nil, err
	}
	if string(b[:len(signature)]) != signature {
		return nil, formatError(0, "compound file signature")
	}
	le := binary.LittleEndian
	h := &rc.Reader.header
	copy(h.CLSID[:], b[8:])
	h.MinorVersion = le.Uint16(b[offMinorVersion:])
	h.MajorVersion = le.Uint16(b[offMajorVersion:])
	shift := le.Uint16(b[offSectorShift:])
	if h.MajorVersion != 3 && h.MajorVersion != 4 {
		switch shift {
		case 9:
			h.MajorVersion = 3
		case 12:
			h.MajorVersion = 4
		default:
			return nil, formatError(offMajorVersion, "major version 3 or 4")
		}
		rc.note(DamagedHeader, offMajorVersion, 2, "major version 3 or 4")
	}
	want := uint16(9)
	if h.MajorVersion == 4 {
		want = 12
	}
	for _, f := range []struct {
		off, size int
		ok        bool
		expected  string
	}{
		{offByteOrder, 2, le.Uint16(b[offByteOrder:]) == 0xFFFE, "byte order mark 0xFFFE"},
		{offSectorShift, 2, shift == want, "sector shift 9 in version 3, 12 in version 4"},
		{offMiniSectorShift, 2, le.Uint16(b[offMiniSectorShift:]) == 6, "mini sector shift 6"},
		{offMiniCutoff, 4, le.Uint32(b[offMiniCutoff:]) == miniCutoff, "mini stream cutoff 4096"},
	} {
		if !f.ok {
			rc.note(DamagedHeader, int64(f.off), int64(f.size), f.expected)
		}
	}
	h.SectorSize = 1 << want
	h.MiniSectorSize = miniSectorSize
	h.MiniStreamCutoff = miniCutoff
	h.DirectorySectors = le.Uint32(b[offDirectorySectors:])
	h.FATSectors = le.Uint32(b[offFATSectors:])
	h.FirstDirectorySector = le.Uint32(b[offFirstDirectory:])
	h.TransactionSignature = le.Uint32(b[offTransaction:])
	h.FirstMiniFATSector = le.Uint32(b[offFirstMiniFAT:])
	h.MiniFATSectors = le.Uint32(b[offMiniFATSectors:])
	h.FirstDIFATSector = le.Uint32(b[offFirstDIFAT:])
	h.DIFATSectors = le.Uint32(b[offDIFATSectors:])
	for i := range h.DIFAT {
		h.DIFAT[i] = le.Uint32(b[offDIFAT+4*i:])
	}

	rc.sectorSize = int64(h.SectorSize)
	// A last sector held only in part counts.
	if rc.src.Size > rc.sectorSize {
		rc.sectors = sectorsFor(rc.src.Size-rc.sectorSize, rc.sectorSize)
		if part := rc.src.Size % rc.sectorSize; part != 0 {
			rc.note(Truncated, rc.src.Size, rc.sectorSize-part, "a whole last sector")
		}
	}
	return h.DIFAT[:], nil
}

// take claims s if it is a sector of the file that nothing else has.
func (rc *recovery) take(s uint32) bool {
	return s <= maxRegularSector && int64(s) < rc.sectors && rc.used.claim(s)
}

// held is how many bytes of sector s the input holds.
func (rc *recovery) held(s uint32) int64 {
	return max(min(rc.sectorSize, rc.src.Size-rc.offset(s)), 0)
}

// readSector reads sector s into buf, filling what the input lacks.
func (rc *recovery) readSector(buf []byte, s uint32, fill byte) error {
	n := rc.held(s)
	for i := n; i < int64(len(buf)); i++ {
		buf[i] = fill
	}
	return rc.src.ReadFull(buf[:n], rc.offset(s), "sector")
}

// link returns what follows s in the FAT: free where the FAT is lost.
func (rc *recovery) link(s uint32) uint32 {
	if int64(s) < int64(len(rc.fat)) {
		return rc.fat[s]
	}
	return freeSector
}

// linkOffset is where the FAT entry of s is, or other if there is none.
func (rc *recovery) linkOffset(s uint32, other int64) int64 {
	per := uint32(rc.sectorSize / 4)
	if i := int64(s / per); i < int64(len(rc.fatAt)) && rc.fatAt[i] != freeSector {
		return rc.offset(rc.fatAt[i]) + int64(s%per)*4
	}
	return other
}

// tables reads what there is of the DIFAT and the FAT.
func (rc *recovery) tables(inHeader []uint32) error {
	h := &rc.Reader.header
	per := rc.sectorSize / 4
	// FAT sectors past those that cover the file's sectors say nothing.
	parts := sectorsFor(rc.sectors, per)
	buf := make([]byte, rc.sectorSize)

	// slots[i] is where the number of the i'th FAT sector is in the file.
	type slot struct {
		sector uint32
		at     int64
	}
	var slots []slot
	for i, s := range inHeader {
		slots = append(slots, slot{s, int64(offDIFAT + 4*i)})
	}
	var difats uint32
	next, at := h.FirstDIFATSector, int64(offFirstDIFAT)
	// A file its header's slots cover has no use for DIFAT sectors.
	for parts > headerDIFAT && int64(len(slots)) < parts && rc.take(next) {
		if err := rc.poll(); err != nil {
			return err
		}
		if err := rc.readSector(buf, next, 0xFF); err != nil {
			return err
		}
		difats++
		for i := range per - 1 {
			slots = append(slots, slot{binary.LittleEndian.Uint32(buf[4*i:]), rc.offset(next) + 4*i})
		}
		at = rc.offset(next) + 4*(per-1)
		next = binary.LittleEndian.Uint32(buf[4*(per-1):])
	}
	if next != endOfChain {
		rc.note(DamagedTable, at, 4, "the end of the DIFAT chain")
	}
	if difats != h.DIFATSectors {
		rc.note(DamagedHeader, offDIFATSectors, 4, "the number of DIFAT sectors")
		h.DIFATSectors = difats
	}

	slots = slots[:min(int64(len(slots)), parts)]
	for len(slots) > 0 && slots[len(slots)-1].sector == freeSector {
		slots = slots[:len(slots)-1]
	}
	rc.fat = make([]uint32, int64(len(slots))*per)
	rc.fatAt = make([]uint32, len(slots))
	var used uint32
	for i, s := range slots {
		part := rc.fat[int64(i)*per:][:per]
		if !rc.take(s.sector) {
			for j := range part {
				part[j] = freeSector
			}
			rc.fatAt[i] = freeSector
			rc.note(DamagedTable, s.at, 4, "a FAT sector inside the file that nothing else uses")
			continue
		}
		if err := rc.poll(); err != nil {
			return err
		}
		if err := rc.readSector(buf, s.sector, 0xFF); err != nil {
			return err
		}
		for j := range part {
			part[j] = binary.LittleEndian.Uint32(buf[4*j:])
		}
		rc.fatAt[i] = s.sector
		used++
	}
	if used == 0 {
		return formatError(offDIFAT, "a usable FAT sector")
	}
	if used != h.FATSectors {
		rc.note(DamagedHeader, offFATSectors, 4, "the number of FAT sectors")
		h.FATSectors = used
	}
	return nil
}

// examine counts sector s, about to be read in search of the directory. It
// reports false, and notes where, if the search has to stop instead; it then
// stays stopped.
func (rc *recovery) examine(s uint32) (bool, error) {
	rc.examined += rc.sectorSize
	if rc.examined > rc.maxBytes {
		if rc.cut == nil {
			rc.cut = &LimitError{Format: format, Limit: "MaxRecoveryBytes", Max: rc.maxBytes, Value: rc.examined}
			rc.cutAt = rc.offset(s)
		}
		return false, nil
	}
	return true, rc.poll()
}

var rootEntryName = func() []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune("Root Entry\x00")) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return b
}()

// findDirectory searches the file for the first directory sector. One the FAT
// marks free is the second choice: writers leave old directories behind. It
// returns freeSector if the search stopped before finding either.
func (rc *recovery) findDirectory() (uint32, error) {
	buf := make([]byte, rc.sectorSize)
	stale := uint32(freeSector)
	for i := range min(rc.sectors, maxRegularSector+1) {
		s := uint32(i)
		if int(s/64) < len(rc.used) && rc.used[s/64]&(1<<(s%64)) != 0 {
			continue
		}
		if ok, err := rc.examine(s); err != nil {
			return 0, err
		} else if !ok {
			break
		}
		if err := rc.readSector(buf, s, 0); err != nil {
			return 0, err
		}
		if EntryType(buf[dirType]) != TypeRoot || string(buf[:len(rootEntryName)]) != string(rootEntryName) {
			continue
		}
		if rc.link(s) != freeSector {
			return s, nil
		}
		if stale == freeSector {
			stale = s
		}
	}
	if stale == freeSector && rc.cut == nil {
		return 0, formatError(offFirstDirectory, "a directory")
	}
	return stale, nil
}

// looksLikeDirectory reports whether every entry of a sector is unused or a
// plausible storage or stream, and how many are the latter.
func looksLikeDirectory(sector []byte) (bool, int) {
	n := 0
	for b := range slices.Chunk(sector, dirEntrySize) {
		switch EntryType(b[dirType]) {
		case 0:
		case TypeStorage, TypeStream:
			length := binary.LittleEndian.Uint16(b[dirNameLength:])
			if length&1 != 0 || length < 4 || length > 64 || b[dirColor] > 1 {
				return false, 0
			}
			n++
		default:
			return false, 0
		}
	}
	return true, n
}

// follow notes how far the entries of a directory sector point.
func (rc *recovery) follow(sector []byte) {
	for b := range slices.Chunk(sector, dirEntrySize) {
		if b[dirType] == 0 {
			continue
		}
		for _, f := range [...]int{dirLeft, dirRight, dirChild} {
			if id := binary.LittleEndian.Uint32(b[f:]); id != NoStream && id <= maxRegularSector {
				rc.farthest = max(rc.farthest, id)
			}
		}
	}
}

// linksPast reports whether an entry in use points past the directory, a sign
// that sectors of it are missing.
func (rc *recovery) linksPast() bool {
	return int64(rc.farthest) >= int64(len(rc.dir)/dirEntrySize)
}

// directory reads the directory's chain. Where it breaks, the sectors that
// follow its last one are taken while they look like directory sectors.
func (rc *recovery) directory(maxEntries int) error {
	h := &rc.Reader.header
	bound := core.Resolve(int64(maxEntries), DefaultMaxDirectoryEntries)
	perSector := rc.sectorSize / dirEntrySize
	add := func(s uint32) error {
		if n := int64(len(rc.dirChain)+1) * perSector; n > bound {
			return &LimitError{Format: format, Limit: "MaxDirectoryEntries", Max: bound, Value: n}
		}
		rc.dirChain = append(rc.dirChain, s)
		rc.dir = slices.Grow(rc.dir, int(rc.sectorSize))
		sector := rc.dir[len(rc.dir) : len(rc.dir)+int(rc.sectorSize)]
		if err := rc.readSector(sector, s, 0); err != nil {
			return err
		}
		rc.dir = rc.dir[:len(rc.dir)+len(sector)]
		rc.follow(sector)
		return rc.poll()
	}

	s := h.FirstDirectorySector
	if !rc.take(s) {
		rc.note(DamagedDirectory, offFirstDirectory, 4, "a directory sector")
		var err error
		if s, err = rc.findDirectory(); err != nil {
			return err
		}
		if s == freeSector {
			return nil
		}
		rc.take(s)
		h.FirstDirectorySector = s
	}
	broken := false
	for {
		if err := add(s); err != nil {
			return err
		}
		next := rc.link(s)
		if next == endOfChain {
			break
		}
		if !rc.take(next) {
			rc.note(DamagedDirectory, rc.linkOffset(s, offFirstDirectory), 4, "the next directory sector")
			broken = true
			break
		}
		s = next
	}

	// A chain ended by ENDOFCHAIN looks whole unless entries point beyond it.
	// Then only a sector with an entry in it, which the FAT holds in a chain,
	// is taken.
	early := !broken && rc.linksPast()
	if !broken && !early {
		return nil
	}
	buf := make([]byte, rc.sectorSize)
	for t := s + 1; t > s; s, t = t, t+1 {
		if t == h.FirstMiniFATSector || early && (rc.link(t) == freeSector || !rc.linksPast()) ||
			int64(t) < int64(len(rc.fat)) && rc.fat[t] == freeSector || int64(t) >= rc.sectors {
			break
		}
		if ok, err := rc.examine(t); err != nil {
			return err
		} else if !ok {
			break
		}
		if err := rc.readSector(buf, t, 0); err != nil {
			return err
		}
		ok, n := looksLikeDirectory(buf)
		if !ok || early && n == 0 || !rc.take(t) {
			break
		}
		if early {
			rc.note(DamagedDirectory, rc.linkOffset(s, offFirstDirectory), 4, "the next directory sector")
		}
		if err := add(t); err != nil {
			return err
		}
	}
	return nil
}

// entriesRepair makes every entry of the directory in memory one the strict
// rules accept, or unused.
func (rc *recovery) entriesRepair() {
	le := binary.LittleEndian
	n := uint32(len(rc.dir) / dirEntrySize)
	rc.repaired = make([]bool, n)
	for id := range n {
		b := rc.slot(id)
		fix := func(field int, length int64, expected string) {
			rc.repaired[id] = true
			rc.noteEntry(DamagedEntry, id, rc.fieldOffset(id, field), length, expected)
		}
		t := EntryType(b[dirType])
		switch {
		case id == 0:
			if t == TypeRoot {
				break
			}
			fix(dirType, 1, "the root storage as the first entry")
			if t != TypeStorage {
				// Nothing to go on: an empty root.
				clear(b)
				copy(b, rootEntryName)
				le.PutUint16(b[dirNameLength:], uint16(len(rootEntryName)))
				b[dirColor] = byte(ColorBlack)
				for _, f := range [...]int{dirLeft, dirRight, dirChild} {
					le.PutUint32(b[f:], NoStream)
				}
				le.PutUint32(b[dirStart:], endOfChain)
			}
			b[dirType] = byte(TypeRoot)
		case t == 0:
			continue
		case t != TypeStorage && t != TypeStream:
			fix(dirType, 1, "object type 0, 1 or 2")
			b[dirType] = 0
			continue
		}
		if b[dirColor] > 1 {
			fix(dirColor, 1, "color 0 or 1")
			b[dirColor] = byte(ColorBlack)
		}

		length := int(le.Uint16(b[dirNameLength:]))
		even := min(length+length&1, dirNameLength)
		units := 0
		for units < even/2-1 && le.Uint16(b[2*units:]) != 0 {
			units++
		}
		sound := length == 2*units+2 && length <= dirNameLength && le.Uint16(b[2*units:]) == 0 &&
			(units > 0 || id == 0)
		if !sound {
			fix(dirNameLength, 2, "a name ending in its only null")
			var name []uint16
			if units == 0 && id != 0 {
				name = append(utf16.Encode([]rune("unnamed-")), utf16.Encode([]rune(strconv.FormatUint(uint64(id), 10)))...)
				units = len(name)
				for i, u := range name {
					le.PutUint16(b[2*i:], u)
				}
			}
			clear(b[2*units : 2*units+2])
			le.PutUint16(b[dirNameLength:], uint16(2*units+2))
		}

		if rc.Reader.header.MajorVersion == 4 && le.Uint64(b[dirSize:]) > math.MaxInt64 {
			fix(dirSize, 8, "a size below 2^63")
			le.PutUint64(b[dirSize:], math.MaxInt64)
		}
		if EntryType(b[dirType]) == TypeStream && le.Uint32(b[dirChild:]) != NoStream {
			fix(dirChild, 4, "no child on a stream")
			le.PutUint32(b[dirChild:], NoStream)
		}
	}
}

// tree links the entries, dropping links that cannot be followed, attaches
// those left over to the root and applies the limits to the names.
func (rc *recovery) tree(limits Limits) error {
	le := binary.LittleEndian
	n := uint32(len(rc.dir) / dirEntrySize)
	rc.entries = make([]*Entry, n)
	rc.root = rc.newEntry(0)
	rc.entries[0] = rc.root
	rc.root.Damaged = rc.repaired[0]

	var count uint64
	inUse := func(id uint32) bool {
		t := EntryType(rc.slot(id)[dirType])
		return t == TypeStorage || t == TypeStream
	}
	place := func(id uint32, parent *Entry) (*Entry, error) {
		count++
		if err := core.CheckEntries(limits, format, count); err != nil {
			return nil, err
		}
		e := rc.newEntry(id)
		e.parent, e.Damaged = parent, rc.repaired[id]
		rc.entries[id] = e
		return e, rc.poll()
	}
	var queue []*Entry
	// walk places what the sibling tree of each queued storage holds.
	walk := func() error {
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			var stack []*Entry
			id, at := rc.slotChild(s.ID), rc.fieldOffset(s.ID, dirChild)
			for {
				for id != NoStream {
					if id >= n || !inUse(id) || rc.entries[id] != nil {
						rc.noteEntry(BadLink, s.ID, at, 4, "the ID of an entry that is in the tree once")
						break
					}
					e, err := place(id, s)
					if err != nil {
						return err
					}
					if e.typ == TypeStorage {
						queue = append(queue, e)
					}
					stack = append(stack, e)
					at = rc.fieldOffset(id, dirLeft)
					id = le.Uint32(rc.slot(id)[dirLeft:])
				}
				if len(stack) == 0 {
					break
				}
				e := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if k := len(s.children); k > 0 && compareNames(s.children[k-1].raw, e.raw) >= 0 {
					rc.noteEntry(BadLink, e.ID, rc.fieldOffset(e.ID, 0), 0, "siblings with unique names in order")
				}
				s.children = append(s.children, e)
				id = e.ID
				at = rc.fieldOffset(id, dirRight)
				id = le.Uint32(rc.slot(id)[dirRight:])
			}
		}
		return nil
	}
	queue = append(queue, rc.root)
	if err := walk(); err != nil {
		return err
	}

	// Entries inside a lost storage go where it goes: find them first.
	inside := make([]bool, n)
	for id := uint32(1); id < n; id++ {
		if !inUse(id) || rc.entries[id] != nil || EntryType(rc.slot(id)[dirType]) != TypeStorage {
			continue
		}
		for stack := []uint32{rc.slotChild(id)}; len(stack) > 0; {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if c >= n || c == id || !inUse(c) || inside[c] || rc.entries[c] != nil {
				continue
			}
			inside[c] = true
			stack = append(stack, le.Uint32(rc.slot(c)[dirLeft:]), le.Uint32(rc.slot(c)[dirRight:]))
		}
	}
	// The second pass takes what only loops among lost storages hold.
	for _, all := range [...]bool{false, true} {
		for id := uint32(1); id < n; id++ {
			if !inUse(id) || rc.entries[id] != nil || inside[id] && !all {
				continue
			}
			e, err := place(id, rc.root)
			if err != nil {
				return err
			}
			e.Damaged = true
			rc.root.children = append(rc.root.children, e)
			rc.noteEntry(OrphanedEntry, id, rc.fieldOffset(id, 0), dirEntrySize, "a storage that holds the entry")
			if e.typ == TypeStorage {
				queue = append(queue, e)
				if err := walk(); err != nil {
					return err
				}
			}
		}
	}

	// Put the siblings in order, orphans among them, and check the names,
	// parents before children.
	order := func(a, b *Entry) int {
		if c := compareNames(a.raw, b.raw); c != 0 {
			return c
		}
		return int(a.ID) - int(b.ID)
	}
	type storage struct {
		e             *Entry
		pathLen, deep int
	}
	for todo := []storage{{e: rc.root}}; len(todo) > 0; todo = todo[1:] {
		s := todo[0]
		kids := s.e.children
		slices.SortFunc(kids, order)
		for _, e := range kids {
			pathLen, deep := safeNameLen(e.raw), s.deep+1
			if s.e != rc.root {
				pathLen += s.pathLen + 1
			}
			if err := core.CheckNameLength(limits, format, pathLen); err != nil {
				return err
			}
			if err := core.CheckDepth(limits, format, e.Name, deep); err != nil {
				return err
			}
			if e.typ == TypeStorage {
				todo = append(todo, storage{e, pathLen, deep})
			}
		}
	}
	return nil
}

func (rc *recovery) slotChild(id uint32) uint32 {
	return binary.LittleEndian.Uint32(rc.slot(id)[dirChild:])
}

// mini reads the mini FAT and finds the mini stream.
func (rc *recovery) mini() error {
	h := &rc.Reader.header
	buf := make([]byte, rc.sectorSize)
	at := int64(offFirstMiniFAT)
	s := h.FirstMiniFATSector
	for s != endOfChain && rc.take(s) {
		if err := rc.poll(); err != nil {
			return err
		}
		if err := rc.readSector(buf, s, 0xFF); err != nil {
			return err
		}
		for i := 0; i < len(buf); i += 4 {
			rc.miniFAT = append(rc.miniFAT, binary.LittleEndian.Uint32(buf[i:]))
		}
		rc.miniFATChain = append(rc.miniFATChain, s)
		at = rc.linkOffset(s, at)
		s = rc.link(s)
	}
	if s != endOfChain {
		rc.note(DamagedMiniStream, at, 4, "the next mini FAT sector")
	}
	if n := uint32(len(rc.miniFATChain)); n != h.MiniFATSectors {
		rc.note(DamagedHeader, offMiniFATSectors, 4, "the number of mini FAT sectors")
		h.MiniFATSectors = n
	}

	declared := int64(binary.LittleEndian.Uint64(rc.slot(0)[dirSize:]))
	if h.MajorVersion == 3 {
		declared &= math.MaxUint32
	}
	needed := declared != 0
	for _, e := range rc.entries {
		if e != nil && e.typ == TypeStream {
			size, _ := rc.streamSize(e.ID) // repaired: in range
			needed = needed || size > 0 && size < miniCutoff
		}
	}
	if !needed {
		return nil
	}
	at = rc.fieldOffset(0, dirStart)
	s = binary.LittleEndian.Uint32(rc.slot(0)[dirStart:])
	var held int64
	for s != endOfChain && rc.take(s) {
		if err := rc.poll(); err != nil {
			return err
		}
		rc.miniStream = append(rc.miniStream, s)
		n := rc.held(s)
		held += n
		if n < rc.sectorSize {
			s = endOfChain
			break
		}
		at = rc.linkOffset(s, at)
		s = rc.link(s)
	}
	if s != endOfChain {
		rc.note(DamagedMiniStream, at, 4, "the next sector of the mini stream")
	}
	// The root's size stands if it fits the chain to within a sector.
	rc.miniSize = held
	chain := int64(len(rc.miniStream)) * rc.sectorSize
	if declared >= 0 && declared <= chain && chain-declared < rc.sectorSize {
		rc.miniSize = min(declared, held)
	} else {
		rc.note(DamagedMiniStream, rc.fieldOffset(0, dirSize), 8, "a mini stream size that fits its chain")
	}
	return nil
}

// streams finds how much of each stream its chain still holds.
func (rc *recovery) streams(limits Limits) error {
	var total int64
	for _, e := range rc.root.All() {
		if e.typ != TypeStream {
			continue
		}
		size, _ := rc.streamSize(e.ID) // repaired: in range
		declared := int64(size)
		e.mini = declared < miniCutoff
		var have int64
		at := rc.fieldOffset(e.ID, dirStart)
		s := e.first
		for have < declared {
			if err := rc.poll(); err != nil {
				return err
			}
			if e.mini {
				start := int64(s) * miniSectorSize
				if int64(s) >= int64(len(rc.miniFAT)) || start >= rc.miniSize || !rc.miniUsed.claim(s) {
					break
				}
				n := min(miniSectorSize, rc.miniSize-start)
				have += n
				if n < miniSectorSize {
					break
				}
				at = rc.entryOffset(rc.miniFATChain, s)
				s = rc.miniFAT[s]
			} else {
				if !rc.take(s) {
					break
				}
				n := rc.held(s)
				have += n
				if n < rc.sectorSize {
					break
				}
				at = rc.linkOffset(s, at)
				s = rc.link(s)
			}
		}
		have = min(have, declared)
		e.size, e.Size, e.DeclaredSize = have, have, declared
		if have < declared {
			e.Damaged = true
			rc.noteEntry(DamagedStream, e.ID, at, declared-have, "a chain as long as the stream's size")
		}
		if err := core.AddSize(limits, format, e.Name, uint64(have), &total); err != nil {
			return err
		}
	}
	return nil
}
