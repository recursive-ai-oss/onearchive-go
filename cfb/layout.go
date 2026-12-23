package cfb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"slices"
	"unicode/utf16"
)

// The values of a FAT entry that are not a sector number ([MS-CFB] 2.1).
const (
	difSector  = 0xFFFFFFFC
	fatSector  = 0xFFFFFFFD
	freeSector = 0xFFFFFFFF
)

var rootName = utf16.Encode([]rune("Root Entry"))

// record is a directory entry being laid out.
type record struct {
	n                  *wnode
	left, right, child uint32
	color              Color
	start              uint32
	size               int64
}

// directory lists the entries depth first, each storage's children in name
// order, and links each set of children as a balanced red-black tree
// ([MS-CFB] 2.6.4).
func directory(root *wnode) []record {
	recs := []record{{n: root, left: NoStream, right: NoStream, child: NoStream, color: ColorBlack}}
	type level struct {
		parent int
		kids   []*wnode // those still to be listed
		ids    []uint32 // of those listed
	}
	open := func(parent int, n *wnode) level {
		kids := make([]*wnode, 0, len(n.kids))
		for _, c := range n.kids {
			kids = append(kids, c)
		}
		slices.SortFunc(kids, func(a, b *wnode) int { return compareNames(a.name, b.name) })
		return level{parent: parent, kids: kids, ids: make([]uint32, 0, len(kids))}
	}
	stack := []level{open(0, root)}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if len(top.kids) == 0 {
			recs[top.parent].child = link(recs, top.ids)
			stack = stack[:len(stack)-1]
			continue
		}
		c := top.kids[0]
		top.kids = top.kids[1:]
		id := len(recs)
		top.ids = append(top.ids, uint32(id))
		recs = append(recs, record{n: c, left: NoStream, right: NoStream, child: NoStream})
		if len(c.kids) > 0 {
			stack = append(stack, open(id, c))
		}
	}
	return recs
}

// link makes a tree of siblings given in name order and returns its top. The
// middle one is the top, so the levels above the deepest are full; all nodes
// are black but those of a deepest level that is not full, which are red.
func link(recs []record, ids []uint32) uint32 {
	depth := 0
	for n := len(ids); n > 0; n >>= 1 {
		depth++
	}
	if len(ids)&(len(ids)+1) == 0 {
		depth = 0 // full: no level is red
	}
	var build func(ids []uint32, level int) uint32
	build = func(ids []uint32, level int) uint32 {
		if len(ids) == 0 {
			return NoStream
		}
		mid := len(ids) / 2
		r := &recs[ids[mid]]
		r.color = ColorBlack
		if level == depth {
			r.color = ColorRed
		}
		r.left = build(ids[:mid], level+1)
		r.right = build(ids[mid+1:], level+1)
		return ids[mid]
	}
	return build(ids, 1)
}

// sectorWriter writes the sectors after the header in order, leaving the range
// lock sector empty when it reaches it ([MS-CFB] 2.8).
type sectorWriter struct {
	ctx    context.Context
	w      *bufio.Writer
	size   int64 // of a sector
	lockAt int64 // bytes before the range lock sector, or -1
	n      int64 // bytes written after the header
	zeros  []byte
}

func (s *sectorWriter) Write(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	total := len(p)
	for len(p) > 0 {
		k := len(p)
		if s.n == s.lockAt {
			if _, err := s.w.Write(s.zeros); err != nil {
				return 0, err
			}
			s.n += s.size
		}
		if s.n < s.lockAt {
			k = int(min(int64(k), s.lockAt-s.n))
		}
		if _, err := s.w.Write(p[:k]); err != nil {
			return 0, err
		}
		s.n += int64(k)
		p = p[k:]
	}
	return total, nil
}

// pad writes zeros up to the next multiple of unit.
func (s *sectorWriter) pad(n, unit int64) error {
	_, err := s.Write(s.zeros[:(unit-n%unit)%unit])
	return err
}

// content copies a stream's bytes.
func (s *sectorWriter) content(n *wnode, buf []byte) error {
	if n.data != nil {
		_, err := s.Write(n.data)
		return err
	}
	src := n.at
	if n.entry != nil {
		src = n.entry.data()
	}
	for off := int64(0); off < n.size; {
		p := buf[:min(int64(len(buf)), n.size-off)]
		got, err := src.ReadAt(p, off)
		if got < len(p) {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return pathError("read", NameFromUTF16(n.name), err)
		}
		if _, err := s.Write(p); err != nil {
			return err
		}
		off += int64(got)
	}
	return nil
}

// write lays the file out and writes it: the header, then the directory, the
// mini FAT, the mini stream, the other streams, the FAT and the DIFAT, each
// chain in one run. With AddFunc streams the mini stream comes after the other
// streams, so that a small one can depend on a large one added before it.
func (w *Writer) write(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ss := int64(512)
	if w.version == 4 {
		ss = 4096
	}
	perSector := ss / 4
	tooBig := &UnsupportedError{Format: format, Feature: "file over 2 GiB in version 3"}
	// Version 3 stops short of the range lock sector; version 4 steps over it.
	most := int64(maxRegularSector)
	if w.version == 3 {
		most = 0x7FFFFF00/ss - 1
	} else {
		tooBig.Feature = "file with more sectors than the format numbers"
	}

	recs := directory(w.root.node)
	var used int64 // sectors before the FAT, not counting the range lock
	take := func(n int64) (first int64, err error) {
		first = used
		if n > most-used {
			return 0, tooBig
		}
		used += n
		return first, nil
	}
	// physical is the number of the i'th sector allocated.
	physical := func(i int64) uint32 {
		if w.version == 4 && i >= int64(w.lock) {
			i++
		}
		return uint32(i)
	}

	dirSectors := sectorsFor(int64(len(recs))*dirEntrySize, ss)
	if _, err := take(dirSectors); err != nil {
		return err
	}
	var miniFAT []uint32
	var large []int // the records of the streams outside the mini stream
	for i := 1; i < len(recs); i++ {
		r := &recs[i]
		if r.n.storage {
			continue
		}
		r.size, r.start, r.n.rec = r.n.size, endOfChain, i
		switch {
		case r.size >= miniCutoff:
			if r.n.fn == nil {
				large = append(large, i)
			}
		case r.size > 0:
			r.start = uint32(len(miniFAT))
			for range sectorsFor(r.size, miniSectorSize) - 1 {
				miniFAT = append(miniFAT, uint32(len(miniFAT))+1)
			}
			miniFAT = append(miniFAT, endOfChain)
		}
	}
	// The large AddFunc streams follow the rest, in the order they are run.
	for _, n := range w.funcs {
		if n.size >= miniCutoff {
			large = append(large, n.rec)
		}
	}
	miniLast := len(w.funcs) > 0
	miniSize := int64(len(miniFAT)) * miniSectorSize
	miniFATSectors := sectorsFor(int64(len(miniFAT))*4, ss)
	miniFATFirst, err := take(miniFATSectors)
	if err != nil {
		return err
	}
	var miniFirst int64
	takeMini := func() (err error) {
		miniFirst, err = take(sectorsFor(miniSize, ss))
		return err
	}
	if !miniLast {
		if err := takeMini(); err != nil {
			return err
		}
	}
	starts := make([]int64, len(large))
	for k, i := range large {
		if starts[k], err = take(sectorsFor(recs[i].size, ss)); err != nil {
			return err
		}
	}

	if miniLast {
		if err := takeMini(); err != nil {
			return err
		}
	}

	// The FAT covers itself, the DIFAT and the range lock sector.
	var nFAT, nDIFAT, total int64
	for {
		total = used + nFAT + nDIFAT
		if w.version == 4 && total > int64(w.lock) {
			total++
		}
		f := sectorsFor(total, perSector)
		d := sectorsFor(max(f-headerDIFAT, 0), perSector-1)
		if f == nFAT && d == nDIFAT {
			break
		}
		nFAT, nDIFAT = f, d
	}
	if total > most {
		return tooBig
	}

	fat := make([]uint32, nFAT*perSector)
	for i := range fat {
		fat[i] = freeSector
	}
	chain := func(first, n int64) uint32 {
		if n == 0 {
			return endOfChain
		}
		for i := first; i < first+n-1; i++ {
			fat[physical(i)] = physical(i + 1)
		}
		fat[physical(first+n-1)] = endOfChain
		return physical(first)
	}
	firstDir := chain(0, dirSectors)
	firstMiniFAT := chain(miniFATFirst, miniFATSectors)
	recs[0].start, recs[0].size = chain(miniFirst, sectorsFor(miniSize, ss)), miniSize
	for k, i := range large {
		recs[i].start = chain(starts[k], sectorsFor(recs[i].size, ss))
	}
	if w.version == 4 && total > int64(w.lock) {
		fat[w.lock] = endOfChain
	}
	for i := range nFAT {
		fat[physical(used+i)] = fatSector
	}
	for i := range nDIFAT {
		fat[physical(used+nFAT+i)] = difSector
	}

	le := binary.LittleEndian
	h := make([]byte, ss)
	copy(h, signature)
	le.PutUint16(h[offMinorVersion:], 0x3E)
	le.PutUint16(h[offMajorVersion:], uint16(w.version))
	le.PutUint16(h[offByteOrder:], 0xFFFE)
	le.PutUint16(h[offSectorShift:], 9)
	if w.version == 4 {
		le.PutUint16(h[offSectorShift:], 12)
		le.PutUint32(h[offDirectorySectors:], uint32(dirSectors))
	}
	le.PutUint16(h[offMiniSectorShift:], 6)
	le.PutUint32(h[offFATSectors:], uint32(nFAT))
	le.PutUint32(h[offFirstDirectory:], firstDir)
	le.PutUint32(h[offMiniCutoff:], miniCutoff)
	le.PutUint32(h[offFirstMiniFAT:], firstMiniFAT)
	le.PutUint32(h[offMiniFATSectors:], uint32(miniFATSectors))
	firstDIFAT := uint32(endOfChain)
	if nDIFAT > 0 {
		firstDIFAT = physical(used + nFAT)
	}
	le.PutUint32(h[offFirstDIFAT:], firstDIFAT)
	le.PutUint32(h[offDIFATSectors:], uint32(nDIFAT))
	// fatAt is the number of the i'th FAT sector, or free past the last.
	fatAt := func(i int64) uint32 {
		if i < nFAT {
			return physical(used + i)
		}
		return freeSector
	}
	for i := range int64(headerDIFAT) {
		le.PutUint32(h[offDIFAT+4*i:], fatAt(i))
	}

	out := bufio.NewWriterSize(w.out, 1<<16)
	if _, err := out.Write(h); err != nil {
		return err
	}
	s := &sectorWriter{ctx: ctx, w: out, size: ss, lockAt: -1, zeros: make([]byte, ss)}
	if w.version == 4 {
		s.lockAt = int64(w.lock) * ss
	}

	var slot [dirEntrySize]byte
	for i := range dirSectors * ss / dirEntrySize {
		clear(slot[:])
		r := record{left: NoStream, right: NoStream, child: NoStream}
		if i < int64(len(recs)) {
			r = recs[i]
		}
		le.PutUint32(slot[dirLeft:], r.left)
		le.PutUint32(slot[dirRight:], r.right)
		le.PutUint32(slot[dirChild:], r.child)
		if n := r.n; n != nil {
			name, t := n.name, TypeStream
			switch {
			case i == 0:
				name, t = rootName, TypeRoot
			case n.storage:
				t = TypeStorage
			}
			for j, u := range name {
				le.PutUint16(slot[2*j:], u)
			}
			le.PutUint16(slot[dirNameLength:], uint16(2*len(name)+2))
			slot[dirType], slot[dirColor] = byte(t), byte(r.color)
			copy(slot[dirCLSID:], n.clsid[:])
			le.PutUint32(slot[dirStateBits:], n.state)
			le.PutUint64(slot[dirCreated:], n.created)
			le.PutUint64(slot[dirModified:], n.modified)
			le.PutUint32(slot[dirStart:], r.start)
			le.PutUint64(slot[dirSize:], uint64(r.size))
		}
		if _, err := s.Write(slot[:]); err != nil {
			return err
		}
	}

	// table writes 32-bit entries, the last sector filled out as free.
	table := func(entries []uint32) error {
		b := make([]byte, 0, ss)
		for _, v := range entries {
			b = le.AppendUint32(b, v)
			if len(b) == cap(b) {
				if _, err := s.Write(b); err != nil {
					return err
				}
				b = b[:0]
			}
		}
		for int64(len(b))%ss != 0 {
			b = le.AppendUint32(b, freeSector)
		}
		_, err := s.Write(b)
		return err
	}
	if err := table(miniFAT); err != nil {
		return err
	}

	buf := make([]byte, 1<<16)
	miniStream := func() error {
		for i := 1; i < len(recs); i++ {
			if r := &recs[i]; !r.n.storage && r.size > 0 && r.size < miniCutoff {
				if err := s.content(r.n, buf); err != nil {
					return err
				}
				if err := s.pad(r.size, miniSectorSize); err != nil {
					return err
				}
			}
		}
		return s.pad(miniSize, ss)
	}
	if !miniLast {
		if err := miniStream(); err != nil {
			return err
		}
	}
	for _, i := range large {
		if recs[i].n.fn != nil {
			continue
		}
		if err := s.content(recs[i].n, buf); err != nil {
			return err
		}
		if err := s.pad(recs[i].size, ss); err != nil {
			return err
		}
	}
	// Small streams are kept for the mini stream; large ones go out as they are
	// made, in the sectors allocated to them above.
	for _, n := range w.funcs {
		if n.size < miniCutoff {
			b := bytes.NewBuffer(make([]byte, 0, n.size))
			if err := produce(ctx, n, b); err != nil {
				return err
			}
			n.data = b.Bytes()
			continue
		}
		if err := produce(ctx, n, s); err != nil {
			return err
		}
		if err := s.pad(n.size, ss); err != nil {
			return err
		}
	}
	if miniLast {
		if err := miniStream(); err != nil {
			return err
		}
	}

	if err := table(fat); err != nil {
		return err
	}
	difat := make([]uint32, perSector)
	for d := range nDIFAT {
		for i := range perSector - 1 {
			difat[i] = fatAt(headerDIFAT + d*(perSector-1) + i)
		}
		difat[perSector-1] = endOfChain
		if d+1 < nDIFAT {
			difat[perSector-1] = physical(used + nFAT + d + 1)
		}
		if err := table(difat); err != nil {
			return err
		}
	}
	return out.Flush()
}
