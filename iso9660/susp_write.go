package iso9660

import (
	"encoding/binary"
	"time"
)

const (
	maxRecord = 254 // an even number of bytes that a length byte holds
	ceLength  = 28
)

func appendBoth16(b []byte, v int) []byte {
	b = binary.LittleEndian.AppendUint16(b, uint16(v))
	return binary.BigEndian.AppendUint16(b, uint16(v))
}

func appendBoth32(b []byte, v int64) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(v))
	return binary.BigEndian.AppendUint32(b, uint32(v))
}

// appendRecordTime writes the 7-byte date of ECMA-119 9.1.5 in GMT.
func appendRecordTime(b []byte, t time.Time) []byte {
	t = t.UTC()
	return append(b, byte(t.Year()-1900), byte(t.Month()), byte(t.Day()),
		byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0)
}

// validTime reports whether the 7-byte date holds t.
func validTime(t time.Time) bool {
	y := t.UTC().Year()
	return y >= 1900 && y <= 1900+255
}

// suspEntry returns an entry of signature sig with the given data.
func suspEntry(sig string, data []byte) []byte {
	return append([]byte{sig[0], sig[1], byte(4 + len(data)), 1}, data...)
}

// areas lays system use entries into a record's system use field and, when
// they do not fit, into continuation areas chained by CE entries.
type areas struct {
	list [][]byte // the record's field first
	room int      // of the area being filled, its CE included
}

// free is what the area being filled can still take besides a CE.
func (a *areas) free() int { return a.room - ceLength - len(a.list[len(a.list)-1]) }

// next closes the area being filled with a CE and starts another.
func (a *areas) next() {
	i := len(a.list) - 1
	a.list[i] = append(a.list[i], suspEntry("CE", make([]byte, 24))...)
	a.list = append(a.list, nil)
	a.room = sectorSize
}

func (a *areas) add(entry []byte) {
	a.list[len(a.list)-1] = append(a.list[len(a.list)-1], entry...)
}

// layout returns the areas of a record whose system use field has room bytes:
// the fixed entries, then the name in NM entries, then the link target in SL
// entries. A name and a target are split to fill each area.
func layout(room int, fixed [][]byte, name []byte, target [][]byte) [][]byte {
	a := &areas{list: [][]byte{nil}, room: room}
	// Everything in the record itself, when it fits.
	var whole []byte
	for _, f := range fixed {
		whole = append(whole, f...)
	}
	if len(name) > 0 && len(name) <= 250 {
		whole = append(whole, suspEntry("NM", append([]byte{0}, name...))...)
	}
	if len(name) <= 250 && len(whole) <= room && target == nil {
		a.list[0] = whole
		return a.list
	}

	for _, f := range fixed {
		if len(f) > a.free() {
			a.next()
		}
		a.add(f)
	}
	for rest := name; len(rest) > 0; {
		n := min(len(rest), a.free()-5, 250)
		if n < min(len(rest), 1) {
			a.next()
			continue
		}
		flags := byte(0)
		if n < len(rest) {
			flags = 1
		}
		a.add(suspEntry("NM", append([]byte{flags}, rest[:n]...)))
		rest = rest[n:]
	}
	a.symlink(target)
	return a.list
}

// symlink writes the components of a link target (IEEE P1282 4.1.3). An empty
// first component is the root.
func (a *areas) symlink(target [][]byte) {
	sl := []byte{0} // flags, then component records
	room := func() int { return min(255-4, a.free()-4) - len(sl) }
	flush := func(more bool) {
		if more {
			sl[0] = 1
		}
		if len(sl) > 1 {
			a.add(suspEntry("SL", sl))
		}
		sl = []byte{0}
	}
	for i, c := range target {
		var flags byte
		switch {
		case i == 0 && len(c) == 0:
			flags = 8
		case string(c) == ".":
			flags, c = 2, nil
		case string(c) == "..":
			flags, c = 4, nil
		}
		for {
			n := min(len(c), room()-2)
			if n < min(len(c), 1) {
				full := a.free()-4 < 255-4
				flush(true)
				if full {
					a.next()
				}
				continue
			}
			f := flags
			if n < len(c) {
				f |= 1
			}
			sl = append(append(sl, f, byte(n)), c[:n]...)
			if c = c[n:]; len(c) == 0 {
				break
			}
		}
	}
	flush(false)
}
