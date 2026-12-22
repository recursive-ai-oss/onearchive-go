package tar

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// checksums returns the sums of a header's bytes, unsigned and signed, with the
// checksum field read as spaces.
func checksums(b *[blockSize]byte) (unsigned, signed int64) {
	var high int64 // bytes of 128 and more
	for i, c := range b {
		if i >= 148 && i < 156 {
			c = ' '
		}
		unsigned += int64(c)
		high += int64(c >> 7)
	}
	return unsigned, unsigned - 256*high
}

// validChecksum accepts either sum: some old writers summed signed bytes.
func validChecksum(b *[blockSize]byte) bool {
	if b[148] == 0 {
		return false
	}
	v, ok := parseNumber(b[148:156])
	unsigned, signed := checksums(b)
	return ok && (v == unsigned || v == signed)
}

// parseNumber parses a numeric header field: octal digits padded with spaces
// or NULs, or the GNU base-256 form, marked by the top bit of the first byte.
func parseNumber(b []byte) (int64, bool) {
	if b[0]&0x80 != 0 {
		v, rest := int64(b[0]&0x7f), b[1:]
		if b[0] == 0xff {
			v = -1
		}
		for _, c := range rest {
			if v > math.MaxInt64>>8 || v < math.MinInt64>>8 {
				return 0, false
			}
			v = v<<8 | int64(c)
		}
		return v, true
	}
	i := 0
	for i < len(b) && b[i] == ' ' {
		i++
	}
	var v int64
	for ; i < len(b) && b[i] != ' ' && b[i] != 0; i++ {
		if b[i] < '0' || b[i] > '7' || v > math.MaxInt64>>3 {
			return 0, false
		}
		v = v<<3 | int64(b[i]-'0')
	}
	return v, true
}

// parseDecimal parses a non-negative decimal number.
func parseDecimal(s string) (int64, bool) {
	v, err := strconv.ParseUint(s, 10, 63)
	return int64(v), err == nil
}

// Times are kept within the years 1 to 9999.
const (
	minSeconds = -62135596800
	maxSeconds = 253402300799
)

func validSeconds(s int64) bool { return s >= minSeconds && s <= maxSeconds }

// gnuTime reads an optional time field of a GNU header.
func gnuTime(field []byte, t *time.Time) bool {
	if field[0] == 0 {
		return true
	}
	v, ok := parseNumber(field)
	if !ok || !validSeconds(v) {
		return false
	}
	if v != 0 {
		*t = time.Unix(v, 0).UTC()
	}
	return true
}

// parseTime parses a pax time: decimal seconds with an optional fraction, of
// which nanoseconds are kept.
func parseTime(s string) (time.Time, bool) {
	abs, negative := strings.CutPrefix(s, "-")
	whole, fraction, _ := strings.Cut(abs, ".")
	sec, ok := parseDecimal(whole)
	if !ok {
		return time.Time{}, false
	}
	var nsec, scale int64 = 0, 1e8
	for _, c := range []byte(fraction) {
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
		nsec += int64(c-'0') * scale
		scale /= 10
	}
	if negative {
		sec, nsec = -sec, -nsec
	}
	if !validSeconds(sec) {
		return time.Time{}, false
	}
	return time.Unix(sec, nsec).UTC(), true
}

// record is one pax record.
type record struct{ key, value string }

// parseRecords appends the records of an extended header to dst. Each is
// "length key=value\n", the length counting the whole record (POSIX pax, "pax
// Extended Header").
func parseRecords(dst []record, data []byte) ([]record, bool) {
	s := string(data)
	for s != "" {
		digits, _, found := strings.Cut(s[:min(len(s), 21)], " ")
		n, ok := parseDecimal(digits)
		if !found || !ok || n > int64(len(s)) || n < int64(len(digits))+4 || s[n-1] != '\n' {
			return dst, false
		}
		key, value, found := strings.Cut(s[len(digits)+1:n-1], "=")
		if !found || key == "" {
			return dst, false
		}
		dst = append(dst, record{key, value})
		s = s[n:]
	}
	return dst, true
}
