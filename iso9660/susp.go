package iso9660

import (
	"bytes"
	"context"
	"encoding/binary"
	"time"
)

// systemUse is what the SUSP and Rock Ridge entries of one record say.
type systemUse struct {
	sp      bool
	skip    int
	px      bool
	mode    int64
	links   int64
	uid     int64
	gid     int64
	serial  int64
	pn      bool
	device  uint64
	name    []byte
	hasName bool
	link    [][]byte // components; the root is an empty first one
	joined  bool     // the last component continues
	hasLink bool
	times   [7]time.Time // in the order of the TF flags
	cl      int64        // block of a relocated directory; -1 if none
	re      bool
	zisofs  int64 // uncompressed size; -1 if none
	rrip    bool  // an ER entry names Rock Ridge
	ext     []string
}

// continuation is a CE entry.
type continuation struct{ block, offset, length int64 }

// both32 reads a number stored in both byte orders (ECMA-119 7.3.3).
func both32(b []byte) (int64, bool) {
	v := binary.LittleEndian.Uint32(b)
	return int64(v), binary.BigEndian.Uint32(b[4:]) == v
}

func both16(b []byte) (int, bool) {
	v := binary.LittleEndian.Uint16(b)
	return int(v), binary.BigEndian.Uint16(b[2:]) == v
}

// numbers reads len(dst) both-endian numbers from b.
func numbers(b []byte, dst ...*int64) bool {
	for i, p := range dst {
		v, ok := both32(b[8*i:])
		if !ok {
			return false
		}
		*p = v
	}
	return true
}

// parseSystemUse reads the entries of one record, following continuation
// areas. area is the record's system use field, at offset off of the image.
func (w *walker) parseSystemUse(ctx context.Context, area []byte, off int64, name string) (*systemUse, error) {
	u := &systemUse{cl: -1, zisofs: -1}
	bad := func(what string) error { return w.r.invalid(off, name, what) }
	var used int64
	var seen map[int64]bool // continuation areas of this record
	for {
		if used += int64(len(area)); used > w.maxSystemUse {
			return nil, &LimitError{Format: formatName, Entry: name, Limit: "MaxSystemUseSize", Max: w.maxSystemUse, Value: used}
		}
		var next *continuation
		// An entry is a signature, its length, a version and data (IEEE P1281 4).
		for len(area) >= 4 && area[0] != 0 {
			n := int(area[2])
			if n < 4 || n > len(area) {
				break // what follows cannot be told apart
			}
			sig, body := string(area[:2]), area[4:n]
			area = area[n:]
			if sig == "ST" {
				break
			}
			if sig == "CE" {
				if len(body) < 24 {
					continue
				}
				c := continuation{}
				if !numbers(body, &c.block, &c.offset, &c.length) {
					return nil, bad("a continuation entry with halves that agree")
				}
				next = &c
				continue
			}
			if !u.entry(sig, body) {
				return nil, bad("numbers whose halves agree in a " + sig + " entry")
			}
		}
		if next == nil || next.length == 0 {
			return u, nil
		}
		// A continuation area lies inside one sector.
		if next.offset >= sectorSize || next.length > sectorSize-next.offset {
			return nil, bad("a continuation area within one sector")
		}
		at := next.block*sectorSize + next.offset
		if err := w.r.src.Check(at, next.length, "a continuation area inside the image"); err != nil {
			return nil, err
		}
		if seen == nil {
			seen = map[int64]bool{}
		}
		if seen[at] {
			return nil, bad("continuation areas that do not loop")
		}
		seen[at] = true
		if w.continued += next.length; w.continued > w.maxContinued {
			return nil, &LimitError{Format: formatName, Limit: "MaxContinuationBytes", Max: w.maxContinued, Value: w.continued}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		area = make([]byte, next.length)
		if err := w.r.src.ReadFull(area, at, "a continuation area"); err != nil {
			return nil, err
		}
		off = at
	}
}

// entry takes one entry in. An entry too short for its kind is passed over;
// false means numbers whose two halves disagree.
func (u *systemUse) entry(sig string, body []byte) bool {
	switch sig {
	case "SP":
		if len(body) >= 3 && body[0] == 0xBE && body[1] == 0xEF {
			u.sp, u.skip = true, int(body[2])
		}
	case "ER":
		if len(body) >= 4 && len(body) >= 4+int(body[0]) {
			id := string(body[4 : 4+int(body[0])])
			u.ext = append(u.ext, id)
			u.rrip = u.rrip || id == "RRIP_1991A" || id == "IEEE_P1282" || id == "IEEE_1282"
		}
	case "PX": // 36 bytes, or 44 with a serial number (IEEE P1282 4.1.1)
		if len(body) >= 32 {
			u.px = true
			if !numbers(body, &u.mode, &u.links, &u.uid, &u.gid) {
				return false
			}
			if len(body) >= 40 {
				return numbers(body[32:], &u.serial)
			}
		}
	case "PN":
		if len(body) >= 16 {
			var high, low int64
			if !numbers(body, &high, &low) {
				return false
			}
			u.pn, u.device = true, uint64(high)<<32|uint64(low)
		}
	case "NM": // flags: 1 continues, 2 ".", 4 ".."
		if len(body) >= 1 && body[0]&6 == 0 {
			u.name, u.hasName = append(u.name, body[1:]...), true
		}
	case "SL":
		if len(body) >= 1 {
			u.symlink(body[1:])
		}
	case "TF":
		if len(body) >= 1 {
			u.timeStamps(body[0], body[1:])
		}
	case "CL":
		if len(body) >= 8 {
			return numbers(body, &u.cl)
		}
	case "RE":
		u.re = true
	case "ZF":
		if len(body) >= 12 {
			return numbers(body[4:], &u.zisofs)
		}
	}
	return true
}

// symlink takes the component records of an SL entry (IEEE P1282 4.1.3).
func (u *systemUse) symlink(b []byte) {
	for len(b) >= 2 && len(b) >= 2+int(b[1]) {
		flags, text := b[0], b[2:2+int(b[1])]
		b = b[2+len(text):]
		switch {
		case flags&2 != 0:
			text = []byte(".")
		case flags&4 != 0:
			text = []byte("..")
		case flags&8 != 0:
			text = nil
		}
		u.hasLink = true
		if u.joined {
			i := len(u.link) - 1
			u.link[i] = append(u.link[i], text...)
		} else {
			u.link = append(u.link, bytes.Clone(text))
		}
		u.joined = flags&1 != 0
	}
}

// timeStamps takes a TF entry: the times its flags name, in the order of the
// bits, in the 7-byte or with bit 7 the 17-byte form (IEEE P1282 4.1.6).
func (u *systemUse) timeStamps(flags byte, b []byte) {
	width, parse := 7, recordTime
	if flags&0x80 != 0 {
		width, parse = 17, volumeTime
	}
	for bit := range u.times {
		if flags&(1<<bit) == 0 {
			continue
		}
		if len(b) < width {
			return
		}
		u.times[bit], b = parse(b[:width]), b[width:]
	}
}

// recordTime reads the 7-byte date: years since 1900, month, day, time of day
// and the offset from GMT in quarter hours (ECMA-119 9.1.5). All zeros means
// not specified.
func recordTime(b []byte) time.Time {
	if [6]byte(b[:6]) == [6]byte{} {
		return time.Time{}
	}
	t := time.Date(1900+int(b[0]), time.Month(b[1]), int(b[2]), int(b[3]), int(b[4]), int(b[5]), 0, time.UTC)
	return t.Add(-time.Duration(int8(b[6])) * 15 * time.Minute)
}

// volumeTime reads the 17-byte date: 16 digits to the hundredth of a second
// and the offset (ECMA-119 8.4.26.1). Zeros, or anything but digits, mean not
// specified.
func volumeTime(b []byte) time.Time {
	var v [7]int
	zero := true
	for i, width := range []int{4, 2, 2, 2, 2, 2, 2} {
		for _, c := range b[:width] {
			if c < '0' || c > '9' {
				return time.Time{}
			}
			v[i] = v[i]*10 + int(c-'0')
		}
		zero = zero && v[i] == 0
		b = b[width:]
	}
	if zero {
		return time.Time{}
	}
	t := time.Date(v[0], time.Month(v[1]), v[2], v[3], v[4], v[5], v[6]*1e7, time.UTC)
	return t.Add(-time.Duration(int8(b[0])) * 15 * time.Minute)
}
