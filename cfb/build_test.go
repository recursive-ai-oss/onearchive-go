package cfb_test

import (
	"encoding/binary"
	"slices"
	"unicode"
	"unicode/utf16"
)

// node is a storage or stream to build a compound file from.
type node struct {
	name     string
	stream   bool
	data     []byte
	kids     []*node
	clsid    [16]byte
	modified uint64
}

func storage(name string, kids ...*node) *node { return &node{name: name, kids: kids} }

func stream(name string, data []byte) *node { return &node{name: name, stream: true, data: data} }

const (
	noStream   = 0xFFFFFFFF
	free       = 0xFFFFFFFF
	endOfChain = 0xFFFFFFFE
	fatSect    = 0xFFFFFFFD
	difSect    = 0xFFFFFFFC
)

// layout is a built file and where its parts are, for tests that damage it.
type layout struct {
	file                    []byte
	sectorSize              int
	directory, fat, miniFAT int // byte offsets of their first sectors
}

// dirField returns the offset of a field of directory entry id.
func (l layout) dirField(id, field int) int { return l.directory + 128*id + field }

// build lays a compound file out from [MS-CFB]: directory, mini FAT, mini
// stream, the larger streams, FAT and DIFAT, every chain contiguous.
func build(major int, root *node) layout {
	ss := 512
	if major == 4 {
		ss = 4096
	}
	le := binary.LittleEndian

	type entry struct {
		n                         *node
		left, right, child, start uint32
		size                      int
	}
	entries := []*entry{{n: root, left: noStream, right: noStream, child: noStream}}
	var add func(parent int, kids []*node)
	add = func(parent int, kids []*node) {
		kids = slices.Clone(kids)
		slices.SortFunc(kids, func(a, b *node) int { return order(a.name, b.name) })
		ids := make([]uint32, len(kids))
		for i, k := range kids {
			ids[i] = uint32(len(entries))
			entries = append(entries, &entry{n: k, left: noStream, right: noStream, child: noStream, size: len(k.data)})
			add(int(ids[i]), k.kids)
		}
		var tree func(lo, hi int) uint32
		tree = func(lo, hi int) uint32 {
			if lo == hi {
				return noStream
			}
			mid := (lo + hi) / 2
			e := entries[ids[mid]]
			e.left, e.right = tree(lo, mid), tree(mid+1, hi)
			return ids[mid]
		}
		entries[parent].child = tree(0, len(ids))
	}
	add(0, root.kids)

	var body []byte // the sectors, header excluded
	var fat []uint32
	// place appends data as one contiguous chain and returns its first sector.
	place := func(data []byte) uint32 {
		if len(data) == 0 {
			return endOfChain
		}
		first := uint32(len(fat))
		n := (len(data) + ss - 1) / ss
		for i := range n {
			fat = append(fat, first+uint32(i)+1)
		}
		fat[len(fat)-1] = endOfChain
		body = append(body, data...)
		body = append(body, make([]byte, n*ss-len(data))...)
		return first
	}

	var mini []byte
	var miniFAT []uint32
	for _, e := range entries[1:] {
		if e.size == 0 || e.size >= 4096 {
			e.start = endOfChain
			continue
		}
		e.start = uint32(len(miniFAT))
		n := (e.size + 63) / 64
		for i := range n {
			miniFAT = append(miniFAT, e.start+uint32(i)+1)
		}
		miniFAT[len(miniFAT)-1] = endOfChain
		mini = append(mini, e.n.data...)
		mini = append(mini, make([]byte, n*64-e.size)...)
	}

	dirSectors := (len(entries)*128 + ss - 1) / ss
	dirStart := place(make([]byte, dirSectors*ss))
	var miniFATBytes []byte
	for _, v := range miniFAT {
		miniFATBytes = le.AppendUint32(miniFATBytes, v)
	}
	for len(miniFATBytes)%ss != 0 {
		miniFATBytes = le.AppendUint32(miniFATBytes, free)
	}
	miniFATStart := place(miniFATBytes)
	entries[0].start, entries[0].size = place(mini), len(mini)
	for _, e := range entries[1:] {
		if e.size >= 4096 {
			e.start = place(e.n.data)
		}
	}

	nfat, ndif := 0, 0
	per := ss / 4
	for {
		f := (len(fat) + nfat + ndif + per - 1) / per
		d := (max(f-109, 0) + per - 2) / (per - 1)
		if f == nfat && d == ndif {
			break
		}
		nfat, ndif = f, d
	}
	fatStart := len(fat)
	difStart := fatStart + nfat
	for range nfat {
		fat = append(fat, fatSect)
	}
	for range ndif {
		fat = append(fat, difSect)
	}
	for len(fat) < nfat*per {
		fat = append(fat, free)
	}
	for _, v := range fat {
		body = le.AppendUint32(body, v)
	}
	for d := range ndif {
		for i := range per - 1 {
			v := uint32(free)
			if n := 109 + d*(per-1) + i; n < nfat {
				v = uint32(fatStart + n)
			}
			body = le.AppendUint32(body, v)
		}
		next := uint32(endOfChain)
		if d+1 < ndif {
			next = uint32(difStart + d + 1)
		}
		body = le.AppendUint32(body, next)
	}

	dir := body[int(dirStart)*ss:][:dirSectors*ss]
	for i := range dirSectors * ss / 128 {
		b := dir[i*128:]
		le.PutUint32(b[68:], noStream)
		le.PutUint32(b[72:], noStream)
		le.PutUint32(b[76:], noStream)
	}
	for i, e := range entries {
		b := dir[i*128:]
		name := e.n.name
		typ := byte(1)
		switch {
		case i == 0:
			name, typ = "Root Entry", 5
		case e.n.stream:
			typ = 2
		}
		u := utf16.Encode([]rune(name))
		for j, c := range u {
			le.PutUint16(b[2*j:], c)
		}
		le.PutUint16(b[64:], uint16(2*len(u)+2))
		b[66], b[67] = typ, 1
		le.PutUint32(b[68:], e.left)
		le.PutUint32(b[72:], e.right)
		le.PutUint32(b[76:], e.child)
		copy(b[80:96], e.n.clsid[:])
		le.PutUint64(b[108:], e.n.modified)
		if i == 0 || e.n.stream {
			le.PutUint32(b[116:], e.start)
			le.PutUint64(b[120:], uint64(e.size))
		}
	}

	h := make([]byte, ss)
	copy(h, "\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1")
	le.PutUint16(h[24:], 0x3E)
	le.PutUint16(h[26:], uint16(major))
	le.PutUint16(h[28:], 0xFFFE)
	shift := uint16(9)
	if major == 4 {
		shift = 12
		le.PutUint32(h[40:], uint32(dirSectors))
	}
	le.PutUint16(h[30:], shift)
	le.PutUint16(h[32:], 6)
	le.PutUint32(h[44:], uint32(nfat))
	le.PutUint32(h[48:], dirStart)
	le.PutUint32(h[56:], 4096)
	le.PutUint32(h[60:], miniFATStart)
	le.PutUint32(h[64:], uint32(len(miniFATBytes)/ss))
	first := uint32(endOfChain)
	if ndif > 0 {
		first = uint32(difStart)
	}
	le.PutUint32(h[68:], first)
	le.PutUint32(h[72:], uint32(ndif))
	for i := range 109 {
		v := uint32(free)
		if i < nfat {
			v = uint32(fatStart + i)
		}
		le.PutUint32(h[76+4*i:], v)
	}
	l := layout{file: append(h, body...), sectorSize: ss}
	l.directory = (int(dirStart) + 1) * ss
	l.fat = (fatStart + 1) * ss
	if miniFATStart != endOfChain {
		l.miniFAT = (int(miniFATStart) + 1) * ss
	}
	return l
}

// order is the comparison of [MS-CFB] 2.6.4.
func order(a, b string) int {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	up := func(u uint16) uint16 { return uint16(unicode.ToUpper(rune(u))) }
	return slices.CompareFunc(x, y, func(a, b uint16) int { return int(up(a)) - int(up(b)) })
}

// pattern returns n bytes that differ from place to place.
func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i) + byte(i>>8)*7 + seed
	}
	return b
}

// message is a small Outlook-like file with a message attached to it.
func message() *node {
	return storage("",
		stream("__substg1.0_0037001F", utf16le("Quarterly report")),
		stream("\x05SummaryInformation", pattern(100, 1)),
		storage("__attach_version1.0_#00000000",
			storage("__substg1.0_3701000D",
				stream("__substg1.0_0037001F", utf16le("The forwarded mail")),
				stream("body", pattern(5000, 2)),
			),
		),
	)
}

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return b
}
