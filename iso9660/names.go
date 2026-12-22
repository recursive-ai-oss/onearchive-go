package iso9660

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// The largest identifiers: levels 2 and 3 allow 30 characters of name and
// extension together, directories 31 (ECMA-119 7.5, 7.6); a Joliet name has at
// most 64 UTF-16 units.
const (
	maxFileName      = 30
	maxDirectoryName = 31
	maxJolietName    = 64
	// How much of an extension is kept when a name has to be cut.
	keptExtension = 8
)

// dCharacters maps s to the characters of identifiers: A to Z, 0 to 9 and '_'
// (ECMA-119 7.4.1).
func dCharacters(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, s)
}

// identifiers gives names to the children of a directory, distinct ones, in
// the order the entries were written.
type identifiers struct {
	taken map[string]bool
	next  map[string]int // the counter to try next for a name
}

// unique returns name(""), or name with the first counter that makes its key
// free.
func (ids *identifiers) unique(name func(counter string) (key, id string)) string {
	key, id := name("")
	if ids.taken[key] {
		base := key
		for i := ids.next[base]; ; i++ {
			counter := strconv.Itoa(i)
			for len(counter) < 3 {
				counter = "0" + counter
			}
			if key, id = name(counter); !ids.taken[key] {
				ids.next[base] = i + 1
				break
			}
		}
	}
	ids.taken[key] = true
	return id
}

// cut returns stem and counter in at most n bytes.
func cut(stem, counter string, n int) string {
	return stem[:max(min(len(stem), n-len(counter)), 0)] + counter
}

// primary returns the identifier of the primary tree (ECMA-119 7.5, 7.6, 10).
func (ids *identifiers) primary(name string, dir bool, level int) []byte {
	if dir {
		limit := maxDirectoryName
		if level == 1 {
			limit = 8
		}
		stem := dCharacters(name)
		return []byte(ids.unique(func(c string) (string, string) {
			id := cut(stem, c, limit)
			return id, id
		}))
	}
	stem, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		stem, ext = name[:i], name[i+1:]
	}
	stem, ext = dCharacters(stem), dCharacters(ext)
	// An extension leaves room for a counter.
	ext = ext[:min(len(ext), maxFileName-5)]
	if level == 1 {
		stem, ext = stem[:min(len(stem), 8)], ext[:min(len(ext), 3)]
	} else if len(stem)+len(ext) > maxFileName {
		ext = ext[:min(len(ext), max(keptExtension, maxFileName-len(stem)))]
		stem = stem[:min(len(stem), maxFileName-len(ext))]
	}
	limit := 8
	if level > 1 {
		limit = maxFileName - len(ext)
	}
	return []byte(ids.unique(func(c string) (string, string) {
		s := cut(stem, c, limit)
		key := s + "." + ext
		if ext == "" {
			key = s // "A." and a directory "A" read as one name
		}
		return key, s + "." + ext + ";1"
	}))
}

// joliet returns the identifier of the Joliet tree in UCS-2, big-endian.
func (ids *identifiers) joliet(name string, dir bool) []byte {
	clean := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`*/:;?\`, r) {
			return '_'
		}
		return r
	}, name)
	stem, ext := utf16.Encode([]rune(clean)), []uint16(nil)
	if i := strings.LastIndexByte(clean, '.'); i > 0 && !dir {
		e := utf16.Encode([]rune(clean[i:]))
		if len(e) <= 2*keptExtension {
			stem, ext = stem[:len(stem)-len(e)], e
		}
	}
	id := ids.unique(func(c string) (string, string) {
		n := max(min(len(stem), maxJolietName-len(ext)-len(c)), 0)
		// A surrogate pair is not cut in two.
		if n > 0 && n < len(stem) && stem[n-1] >= 0xD800 && stem[n-1] < 0xDC00 {
			n--
		}
		s := string(utf16.Decode(slices.Concat(stem[:n], utf16.Encode([]rune(c)), ext)))
		return s, s
	})
	if !dir {
		id += ";1"
	}
	var b []byte
	for _, u := range utf16.Encode([]rune(id)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

// comparePadded compares two texts as if the shorter were filled with spaces
// (ECMA-119 9.3).
func comparePadded(a, b []rune) int {
	for i := range max(len(a), len(b)) {
		x, y := ' ', ' '
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return int(x - y)
		}
	}
	return 0
}

// sortKey splits an identifier into file name and extension, by which records
// are ordered (ECMA-119 9.3).
func sortKey(id []byte, joliet bool) (name, ext []rune) {
	var text []rune
	if joliet {
		units := make([]uint16, len(id)/2)
		for i := range units {
			units[i] = binary.BigEndian.Uint16(id[2*i:])
		}
		text = utf16.Decode(units)
	} else {
		text = []rune(string(id))
	}
	if i := slices.Index(text, ';'); i >= 0 {
		text = text[:i]
	}
	if i := slices.Index(text, '.'); i >= 0 {
		return text[:i], text[i+1:]
	}
	return text, nil
}

// identify names the children of dir in one tree and returns them in the order
// of their records.
func identify(dir *node, tree, level int) []*node {
	ids := identifiers{taken: map[string]bool{}, next: map[string]int{}}
	type key struct {
		name, ext []rune
		n         *node
	}
	keys := make([]key, len(dir.children))
	for i, c := range dir.children {
		isDir := c.inode.typ == TypeDir
		var id []byte
		if tree == 0 {
			id = ids.primary(c.name, isDir, level)
		} else {
			id = ids.joliet(c.name, isDir)
		}
		c.trees[tree].id = id
		name, ext := sortKey(id, tree == 1)
		keys[i] = key{name, ext, c}
	}
	slices.SortFunc(keys, func(a, b key) int {
		if d := comparePadded(a.name, b.name); d != 0 {
			return d
		}
		if d := comparePadded(a.ext, b.ext); d != 0 {
			return d
		}
		return bytes.Compare(a.n.trees[tree].id, b.n.trees[tree].id)
	})
	order := make([]*node, len(keys))
	for i, k := range keys {
		order[i] = k.n
	}
	return order
}
