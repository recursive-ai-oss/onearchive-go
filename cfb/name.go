package cfb

import (
	"io/fs"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Metadata is what a storage records about itself besides its name. The zero
// Metadata records nothing.
type Metadata struct {
	// CLSID is the storage's object class.
	CLSID CLSID
	// StateBits are the storage's user-defined flags.
	StateBits uint32
	// Created and Modified are stored to 100 ns. A zero Time stands for the
	// FILETIME below. A time before 1601 cannot be stored and is refused.
	Created, Modified time.Time
	// CreatedFileTime and ModifiedFileTime are stored values (100 ns since
	// 1601-01-01 UTC), used when the Time beside them is zero. They reach the
	// values a Time read from a file cannot hold. 0 means not recorded.
	CreatedFileTime, ModifiedFileTime uint64
}

// Metadata returns what the entry records, for giving to a Writer.
func (e *Entry) Metadata() Metadata {
	return Metadata{CLSID: e.CLSID, StateBits: e.StateBits,
		Created: e.Created, Modified: e.Modified,
		CreatedFileTime: e.CreatedFileTime, ModifiedFileTime: e.ModifiedFileTime}
}

// fileTime is the stored form of a time, raw standing in for the zero Time.
func fileTime(t time.Time, raw uint64) (uint64, bool) {
	if t.IsZero() {
		return raw, true
	}
	const (
		ticksPerSecond = 10_000_000
		unixEpoch      = 11_644_473_600
	)
	s := t.Unix()
	if s < -unixEpoch || s > int64(^uint64(0)/ticksPerSecond)-unixEpoch-1 {
		return 0, false
	}
	return uint64(s+unixEpoch)*ticksPerSecond + uint64(t.Nanosecond()/100), true
}

// NameFromUTF16 returns the string for a name given as UTF-16 code units, for
// any method that takes a name. For well-formed UTF-16 it is the ordinary UTF-8
// string. A surrogate without its partner, which UTF-8 cannot hold, takes the
// three bytes UTF-8 would give its value, so that no name is out of reach.
func NameFromUTF16(name []uint16) string {
	b := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		r := rune(name[i])
		if utf16.IsSurrogate(r) {
			if i+1 < len(name) {
				if p := utf16.DecodeRune(r, rune(name[i+1])); p != utf8.RuneError {
					b = utf8.AppendRune(b, p)
					i++
					continue
				}
			}
			b = append(b, 0xE0|byte(r>>12), 0x80|byte(r>>6)&0x3F, 0x80|byte(r)&0x3F)
			continue
		}
		b = utf8.AppendRune(b, r)
	}
	return string(b)
}

// nameUnits is the inverse of NameFromUTF16. It reports false for a string that
// is neither UTF-8 nor made by it.
func nameUnits(s string) ([]uint16, bool) {
	u := make([]uint16, 0, len(s))
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			// A lone surrogate: ED, A0..BF, 80..BF.
			if len(s) < 3 || s[0] != 0xED || s[1]&0xE0 != 0xA0 || s[2]&0xC0 != 0x80 {
				return nil, false
			}
			r, n = 0xD000|rune(s[1]&0x3F)<<6|rune(s[2]&0x3F), 3
			u = append(u, uint16(r))
		} else {
			u = utf16.AppendRune(u, r)
		}
		s = s[n:]
	}
	return u, true
}

// ParsePath turns a path of safe names, as Entry.All yields them, back into
// stored names: components separated by '/', in each of which '%' and four
// uppercase hex digits stand for that UTF-16 code unit. Any other '%' is
// itself. Empty components are skipped. The components "." and ".." are
// refused with an error matching fs.ErrInvalid; their escaped forms, "%002E"
// and "%002E%002E", give those names.
func ParsePath(path string) ([]string, error) {
	var names []string
	for part := range strings.SplitSeq(path, "/") {
		switch part {
		case "":
			continue
		case ".", "..":
			return nil, &fs.PathError{Op: "parse", Path: path, Err: fs.ErrInvalid}
		}
		u, ok := nameUnits(part)
		if !ok {
			return nil, &fs.PathError{Op: "parse", Path: path, Err: fs.ErrInvalid}
		}
		out := u[:0]
		for i := 0; i < len(u); i++ {
			if u[i] == '%' && i+4 < len(u) {
				if v, ok := hex4(u[i+1 : i+5]); ok {
					out = append(out, v)
					i += 4
					continue
				}
			}
			out = append(out, u[i])
		}
		names = append(names, NameFromUTF16(out))
	}
	return names, nil
}

func hex4(u []uint16) (v uint16, ok bool) {
	for _, c := range u {
		switch {
		case c >= '0' && c <= '9':
			v = v<<4 | (c - '0')
		case c >= 'A' && c <= 'F':
			v = v<<4 | (c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}
