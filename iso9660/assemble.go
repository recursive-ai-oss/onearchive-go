package iso9660

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// The largest extent of a file in several, a whole number of sectors.
const maxExtent = 0xFFFFF800

// The indices of the two trees.
const (
	primaryTree = 0
	jolietTree  = 1
)

// The records a node has: "." and ".." of a directory, and its own in its
// parent.
const (
	dotRecord = iota
	dotDotRecord
	ownRecord
)

// The extension the root declares (IEEE P1281 5.5).
var extensionReference = suspEntry("ER", []byte("\x0a\x0a\x0a\x01RRIP_1991AROCK RIDGEIEEE P1282"))

// fixedEntries returns the entries of fixed length that describe in: PX, TF and
// for a device PN.
func fixedEntries(in *inode, links int64) [][]byte {
	px := appendBoth32(appendBoth32(nil, in.mode), links)
	px = appendBoth32(appendBoth32(appendBoth32(px, in.uid), in.gid), in.serial)
	flags, stamps := byte(2), appendRecordTime(nil, in.mtime)
	if !in.atime.IsZero() {
		flags, stamps = flags|4, appendRecordTime(stamps, in.atime)
	}
	if !in.ctime.IsZero() {
		flags, stamps = flags|8, appendRecordTime(stamps, in.ctime)
	}
	out := [][]byte{suspEntry("PX", px), suspEntry("TF", append([]byte{flags}, stamps...))}
	if in.typ == TypeChar || in.typ == TypeBlock {
		out = append(out, suspEntry("PN", appendBoth32(appendBoth32(nil, in.major), in.minor)))
	}
	return out
}

// recordLength is the length of a record without system use.
func recordLength(identifier int) int { return 33 + identifier + 1 - identifier&1 }

// links returns the link count of a node: for a directory its two names and
// the ".." of each directory in it.
func links(n *node) int64 {
	if n.inode.typ != TypeDir {
		return n.inode.links
	}
	return int64(2 + n.subdirs)
}

// systemUse lays out the Rock Ridge entries of the records of n.
func (w *Writer) systemUse(n *node) {
	self := &n.trees[primaryTree].self
	if n.inode.typ == TypeDir {
		fixed := fixedEntries(n.inode, links(n))
		room := maxRecord - recordLength(1)
		if n == w.root {
			// SP comes first; ER is long, and goes where there is room.
			fixed = append([][]byte{suspEntry("SP", []byte{0xBE, 0xEF, 0})}, append(fixed, extensionReference)...)
		}
		self[dotRecord] = layout(room, fixed, nil, nil)
		up := n.parent
		if up == nil {
			up = n
		}
		self[dotDotRecord] = layout(room, fixedEntries(up.inode, links(up)), nil, nil)
	}
	if n != w.root {
		room := maxRecord - recordLength(len(n.trees[primaryTree].id))
		self[ownRecord] = layout(room, fixedEntries(n.inode, links(n)), n.raw, n.inode.target)
	}
}

// extentsOf returns how many records a file takes.
func extentsOf(in *inode) int {
	if in.typ != TypeReg || in.size <= maxExtent {
		return 1
	}
	return int((in.size + maxExtent - 1) / maxExtent)
}

// image is the layout being made.
type image struct {
	w     *Writer
	trees int
	order [2][]*node
	// Where things are, in blocks.
	tables        [2]int64 // the little-endian path table; the big-endian follows
	tableSize     [2]int64
	continuations int64    // the first block of continuation areas
	areas         []byte   // their content
	places        []ceSpot // one per continuation area
	nextPlace     int
	data, total   int64
}

// ceSpot is where a continuation area is.
type ceSpot struct{ block, offset, length int64 }

// field returns the system use field of the record laid out in l, its CE
// entries pointing at the places given to the areas.
func (m *image) field(l [][]byte) []byte {
	if len(l) == 0 {
		return nil
	}
	if len(l) == 1 {
		return l[0]
	}
	places := m.places[m.nextPlace : m.nextPlace+len(l)-1]
	m.nextPlace += len(places)
	point := func(area []byte, p ceSpot) []byte {
		b := appendBoth32(appendBoth32(appendBoth32(nil, p.block), p.offset), p.length)
		copy(area[len(area)-len(b):], b)
		return area
	}
	for i := 1; i < len(l); i++ {
		p := places[i-1]
		area := bytes.Clone(l[i])
		if i+1 < len(l) {
			point(area, places[i])
		}
		copy(m.areas[(p.block-m.continuations)*sectorSize+p.offset:], area)
	}
	return point(bytes.Clone(l[0]), places[0])
}

// place gives each continuation area of l its spot; an area does not cross a
// sector.
func (m *image) place(l [][]byte, used *int64) {
	for i := 1; i < len(l); i++ {
		n := int64(len(l[i]))
		if *used%sectorSize+n > sectorSize {
			*used += sectorSize - *used%sectorSize
		}
		m.places = append(m.places, ceSpot{*used / sectorSize, *used % sectorSize, n})
		*used += n
	}
}

// appendRecord appends a directory record (ECMA-119 9.1) to dir, moving to the next
// sector when it would cross one (6.8.1.1).
func appendRecord(dir []byte, id []byte, block, size int64, t time.Time, flags byte, systemUse []byte) []byte {
	n := recordLength(len(id)) + len(systemUse)
	n += n & 1
	if len(dir)%sectorSize+n > sectorSize {
		dir = append(dir, make([]byte, sectorSize-len(dir)%sectorSize)...)
	}
	end := len(dir) + n
	dir = append(dir, byte(n), 0)
	dir = appendBoth32(appendBoth32(dir, block), size)
	dir = append(appendRecordTime(dir, t), flags, 0, 0)
	dir = appendBoth16(dir, 1)
	dir = append(append(dir, byte(len(id))), id...)
	if len(id)%2 == 0 {
		dir = append(dir, 0)
	}
	dir = append(dir, systemUse...)
	return append(dir, make([]byte, end-len(dir))...)
}

// dataBlock returns where a file's content starts, 0 for an empty one.
func (m *image) dataBlock(in *inode) int64 {
	if in.size == 0 || in.typ != TypeReg {
		return 0
	}
	return m.data + in.offset/sectorSize
}

// directory returns the extent of d in one tree. Called first without places,
// for its length, and again to fill it.
func (m *image) directory(d *node, tree int, final bool) []byte {
	use := func(n *node, which int) []byte {
		if tree != primaryTree || !m.w.cfg.rockRidge {
			return nil
		}
		l := n.trees[primaryTree].self[which]
		if final {
			return m.field(l)
		}
		return l[0]
	}
	up := d.parent
	if up == nil {
		up = d
	}
	here, above := &d.trees[tree], &up.trees[tree]
	out := appendRecord(nil, []byte{0}, here.block, here.size, d.inode.mtime, flagDirectory, use(d, dotRecord))
	out = appendRecord(out, []byte{1}, above.block, above.size, up.inode.mtime, flagDirectory, use(d, dotDotRecord))
	for _, c := range here.order {
		in, id := c.inode, c.trees[tree].id
		if in.typ == TypeDir {
			t := &c.trees[tree]
			out = appendRecord(out, id, t.block, t.size, in.mtime, flagDirectory, use(c, ownRecord))
			continue
		}
		block, left := m.dataBlock(in), int64(0)
		if in.typ == TypeReg {
			left = in.size
		}
		su := use(c, ownRecord)
		for i := range extentsOf(in) {
			size, flags := min(left, maxExtent), byte(0)
			if i+1 < extentsOf(in) {
				flags = flagMultiExtent
			}
			out = appendRecord(out, id, block, size, in.mtime, flags, su)
			block, left = block+size/sectorSize, left-size
		}
	}
	return append(out, make([]byte, (sectorSize-len(out)%sectorSize)%sectorSize)...)
}

// pathTable returns the path table of a tree (ECMA-119 9.4) in one byte order.
func (m *image) pathTable(tree int, order binary.AppendByteOrder) []byte {
	var out []byte
	for _, d := range m.order[tree] {
		id := d.trees[tree].id
		parent := 1
		if d.parent != nil {
			parent = d.parent.trees[tree].number
		} else {
			id = []byte{0}
		}
		out = append(out, byte(len(id)), 0)
		out = order.AppendUint32(out, uint32(d.trees[tree].block))
		out = order.AppendUint16(out, uint16(parent))
		out = append(out, id...)
		if len(id)%2 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

func sectors(n int64) int64 { return (n + sectorSize - 1) / sectorSize }

// plan names everything and gives it its place.
func (w *Writer) plan(ctx context.Context) (*image, error) {
	m := &image{w: w, trees: 1}
	if w.cfg.joliet {
		m.trees = 2
	}
	// Directories in path table order (ECMA-119 6.9.1): by level, then the
	// parent's number, then the identifier.
	for tree := range m.trees {
		list := []*node{w.root}
		for i := 0; i < len(list); i++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			d := list[i]
			d.trees[tree].number = i + 1
			d.trees[tree].order = identify(d, tree, w.cfg.level)
			var below []*node
			for _, c := range d.trees[tree].order {
				if c.inode.typ == TypeDir {
					below = append(below, c)
				}
			}
			slices.SortFunc(below, func(a, b *node) int { return bytes.Compare(a.trees[tree].id, b.trees[tree].id) })
			list = append(list, below...)
		}
		m.order[tree] = list
	}
	if w.cfg.rockRidge {
		nodes := []*node{w.root}
		for i := 0; i < len(nodes); i++ {
			nodes = append(nodes, nodes[i].children...)
		}
		for _, n := range nodes {
			w.systemUse(n)
		}
	}
	for tree := range m.trees {
		for _, d := range m.order[tree] {
			d.trees[tree].size = int64(len(m.directory(d, tree, false)))
		}
	}

	at := int64(firstDescriptor + 1 + m.trees) // the descriptors and terminator
	for tree := range m.trees {
		m.tables[tree] = at
		m.tableSize[tree] = int64(len(m.pathTable(tree, binary.LittleEndian)))
		at += 2 * sectors(m.tableSize[tree])
	}
	for _, d := range m.order[primaryTree] {
		d.trees[primaryTree].block = at
		at += d.trees[primaryTree].size / sectorSize
	}
	// The continuation areas follow the primary directories, in the order
	// their records are written, near the directory a reader is parsing.
	var used int64
	if w.cfg.rockRidge {
		for _, d := range m.order[primaryTree] {
			m.place(d.trees[primaryTree].self[dotRecord], &used)
			m.place(d.trees[primaryTree].self[dotDotRecord], &used)
			for _, c := range d.trees[primaryTree].order {
				m.place(c.trees[primaryTree].self[ownRecord], &used)
			}
		}
	}
	m.continuations = at
	for i := range m.places {
		m.places[i].block += at
	}
	m.areas = make([]byte, sectors(used)*sectorSize)
	at += sectors(used)
	if w.cfg.joliet {
		for _, d := range m.order[jolietTree] {
			d.trees[jolietTree].block = at
			at += d.trees[jolietTree].size / sectorSize
		}
	}
	m.data = at
	m.total = at + w.data.Len()/sectorSize
	if m.total > 1<<32-1 {
		return nil, &UnsupportedError{Format: formatName, Feature: "an image of more than 2^32 blocks"}
	}
	return m, nil
}

// descriptor returns the primary or Joliet volume descriptor (ECMA-119 8.4,
// 8.5).
func (m *image) descriptor(tree int) []byte {
	v := &m.w.cfg.volume
	b := make([]byte, sectorSize)
	b[0] = 1
	copy(b[1:], "CD001\x01")
	text := func(at, n int, s string) {
		field := b[at : at+n]
		if tree == primaryTree {
			copy(field[copy(field, s):], strings.Repeat(" ", n))
			return
		}
		// UCS-2, filled with its spaces.
		units := utf16.Encode([]rune(s))
		for i := 0; i+1 < n; i += 2 {
			u := uint16(' ')
			if i/2 < len(units) {
				u = units[i/2]
			}
			binary.BigEndian.PutUint16(field[i:], u)
		}
	}
	text(8, 32, v.SystemID)
	text(40, 32, v.VolumeID)
	copy(b[80:], appendBoth32(nil, m.total))
	if tree == jolietTree {
		b[0] = 2
		copy(b[88:], "%/E") // UCS-2 level 3
	}
	copy(b[120:], appendBoth16(appendBoth16(appendBoth16(nil, 1), 1), sectorSize))
	copy(b[132:], appendBoth32(nil, m.tableSize[tree]))
	binary.LittleEndian.PutUint32(b[140:], uint32(m.tables[tree]))
	binary.BigEndian.PutUint32(b[148:], uint32(m.tables[tree]+sectors(m.tableSize[tree])))
	root := &m.w.root.trees[tree]
	copy(b[156:], appendRecord(nil, []byte{0}, root.block, root.size, m.w.root.inode.mtime, flagDirectory, nil))
	text(190, 128, v.VolumeSetID)
	text(318, 128, v.PublisherID)
	text(446, 128, v.PreparerID)
	text(574, 128, v.ApplicationID)
	for _, at := range []int{702, 739, 776} { // copyright, abstract, bibliography
		text(at, 37, "")
	}
	for i, t := range []time.Time{v.Created, v.Modified, {}, {}} {
		field := b[813+17*i:][:17]
		copy(field, "0000000000000000")
		if !t.IsZero() {
			copy(field, strings.Replace(t.UTC().Format("20060102150405.00"), ".", "", 1))
		}
	}
	b[881] = 1
	return b
}

// assemble writes the image.
func (w *Writer) assemble(ctx context.Context) error {
	m, err := w.plan(ctx)
	if err != nil {
		return err
	}
	o := &w.out
	o.Zeros(firstDescriptor * sectorSize)
	for tree := range m.trees {
		o.Write(m.descriptor(tree))
	}
	end := make([]byte, sectorSize)
	copy(end, "\xffCD001\x01")
	o.Write(end)
	for tree := range m.trees {
		for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
			t := m.pathTable(tree, order)
			o.Write(t)
			o.Zeros(sectors(int64(len(t)))*sectorSize - int64(len(t)))
		}
	}
	// The continuation areas are filled as the primary directories are made,
	// and follow them.
	for tree := range m.trees {
		for _, d := range m.order[tree] {
			if err := ctx.Err(); err != nil {
				return err
			}
			o.Write(m.directory(d, tree, true))
		}
		if tree == primaryTree {
			o.Write(m.areas)
		}
	}
	if o.Err != nil {
		return o.Err
	}
	return w.data.CopyTo(ctx, o)
}
