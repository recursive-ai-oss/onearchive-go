package zip

import (
	"encoding/binary"
	"hash/crc32"
	"time"
)

// Extra field IDs (APPNOTE 4.5.2 and 4.6).
const (
	extraZip64          = 0x0001
	extraNTFS           = 0x000a
	extraTimestamp      = 0x5455
	extraUnicodeComment = 0x6375
	extraUnicodePath    = 0x7075
	extraAES            = 0x9901
)

// findExtra returns the data of the first record with the ID. Records after a
// malformed one are not found.
func findExtra(extra []byte, id uint16) ([]byte, bool) {
	for len(extra) >= 4 {
		got := binary.LittleEndian.Uint16(extra)
		n := int(binary.LittleEndian.Uint16(extra[2:]))
		if n > len(extra)-4 {
			break
		}
		if got == id {
			return extra[4 : 4+n], true
		}
		extra = extra[4+n:]
	}
	return nil, false
}

// parseAES reads the WinZip AES field: version, vendor "AE", strength and the
// real compression method. It reports false for a missing or malformed field.
func parseAES(extra []byte) (aesField, bool) {
	d, ok := findExtra(extra, extraAES)
	if !ok || len(d) != 7 || d[2] != 'A' || d[3] != 'E' || d[4] < 1 || d[4] > 3 {
		return aesField{}, false
	}
	f := aesField{version: d[0], strength: d[4], method: Method(binary.LittleEndian.Uint16(d[5:]))}
	if d[1] != 0 || f.version < 1 || f.version > 2 || f.method == AES {
		return aesField{}, false
	}
	return f, true
}

// zip64Fields replaces the saturated values from the ZIP64 field, which holds
// only those, in this order (APPNOTE 4.5.3). A nil pointer is a value the header
// does not have. It reports false if a saturated value has no replacement.
func zip64Fields(extra []byte, size, csize, offset *uint64, disk *uint32) bool {
	d, _ := findExtra(extra, extraZip64)
	for _, v := range [...]*uint64{size, csize, offset} {
		if v == nil || *v != max32 {
			continue
		}
		if len(d) < 8 {
			return false
		}
		*v, d = binary.LittleEndian.Uint64(d), d[8:]
	}
	if disk != nil && *disk == max16 {
		if len(d) < 4 {
			return false
		}
		*disk = binary.LittleEndian.Uint32(d)
	}
	return true
}

// decodeText decodes a stored name or comment (APPNOTE 4.4.4 bit 11, 4.6.8,
// 4.6.9).
func (c *readerConfig) decodeText(raw []byte, flags uint16, extra []byte, unicodeID uint16) string {
	if len(raw) == 0 {
		return ""
	}
	if flags&FlagUTF8 != 0 {
		return string(raw)
	}
	if d, ok := findExtra(extra, unicodeID); ok && len(d) >= 5 && d[0] == 1 &&
		binary.LittleEndian.Uint32(d[1:]) == crc32.ChecksumIEEE(raw) {
		return string(d[5:])
	}
	return c.decodeLegacy(raw)
}

func (c *readerConfig) decodeLegacy(raw []byte) string {
	if c.decodeName != nil {
		return c.decodeName(raw)
	}
	return decodeCP437(raw)
}

// filetimeEpoch is 1970-01-01 in 100 ns units since 1601-01-01.
const filetimeEpoch = 116444736000000000

func fromFiletime(v uint64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	ticks := int64(v - filetimeEpoch) // wraps to negative before 1970
	return time.Unix(ticks/1e7, ticks%1e7*100).UTC()
}

// fromDOS reads an MS-DOS date and time as UTC (APPNOTE 4.4.6). An impossible
// value gives the zero time.
func fromDOS(date, clock uint16) time.Time {
	y, mo, d := int(date>>9)+1980, time.Month(date>>5&15), int(date&31)
	h, mi, s := int(clock>>11), int(clock>>5&63), int(clock&31)*2
	if mo < 1 || mo > 12 || d < 1 || h > 23 || mi > 59 || s > 59 {
		return time.Time{}
	}
	t := time.Date(y, mo, d, h, mi, s, 0, time.UTC)
	if t.Day() != d {
		return time.Time{} // a day the month does not have
	}
	return t
}

// setTimes fills the times: the NTFS field (APPNOTE 4.5.5) wins over the
// extended timestamp field, which wins over the DOS date and time.
func (h *Header) setTimes() {
	h.Modified, h.Accessed, h.Created = time.Time{}, time.Time{}, time.Time{}
	if d, ok := findExtra(h.Extra, extraNTFS); ok && len(d) >= 4 {
		for d = d[4:]; len(d) >= 4; {
			tag, n := binary.LittleEndian.Uint16(d), int(binary.LittleEndian.Uint16(d[2:]))
			if n > len(d)-4 {
				break
			}
			if tag == 1 && n >= 24 {
				h.Modified = fromFiletime(binary.LittleEndian.Uint64(d[4:]))
				h.Accessed = fromFiletime(binary.LittleEndian.Uint64(d[12:]))
				h.Created = fromFiletime(binary.LittleEndian.Uint64(d[20:]))
			}
			d = d[4+n:]
		}
	}
	if d, ok := findExtra(h.Extra, extraTimestamp); ok && len(d) >= 1 {
		flags := d[0]
		d = d[1:]
		// The central directory may set all three bits and hold one time.
		for i, t := range [...]*time.Time{&h.Modified, &h.Accessed, &h.Created} {
			if flags&(1<<i) == 0 || len(d) < 4 {
				continue
			}
			if t.IsZero() {
				*t = time.Unix(int64(int32(binary.LittleEndian.Uint32(d))), 0).UTC()
			}
			d = d[4:]
		}
	}
	if h.Modified.IsZero() {
		h.Modified = fromDOS(h.DOSDate, h.DOSTime)
	}
}
