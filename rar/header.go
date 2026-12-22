package rar

import (
	"encoding/binary"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// Header types and flags.
const (
	typeMain       = 1
	typeFile       = 2
	typeService    = 3
	typeEncryption = 4
	typeEnd        = 5

	flagExtra    = 0x01
	flagData     = 0x02
	flagFromPrev = 0x08
	flagToNext   = 0x10

	fileDirectory   = 0x01
	fileMtime       = 0x02
	fileCRC         = 0x04
	fileUnknownSize = 0x08

	endNotLast = 0x01

	maxHeaderSizeBytes = 3 // of the header size field, so a header is at most 2 MiB
)

// fields reads the parts of a header. After the first failure, which bad holds,
// every read returns zero.
type fields struct {
	p   []byte
	bad string // what was expected
}

func (f *fields) fail(expected string) {
	if f.bad == "" {
		f.bad = expected
	}
	f.p = nil
}

func (f *fields) bytes(n uint64) []byte {
	if n > uint64(len(f.p)) {
		f.fail("a field that ends inside its header or record")
		return nil
	}
	b := f.p[:n]
	f.p = f.p[n:]
	return b
}

// vint reads a variable length integer of at most 64 bits in at most 10 bytes.
func (f *fields) vint() uint64 {
	var v uint64
	for i := 0; i < 10; i++ {
		b := f.bytes(1)
		if b == nil {
			return 0
		}
		if i == 9 && b[0] > 1 {
			break
		}
		v |= uint64(b[0]&0x7F) << (7 * i)
		if b[0] < 0x80 {
			return v
		}
	}
	f.fail("a variable length integer of at most 64 bits")
	return 0
}

func (f *fields) u32() uint32 {
	if b := f.bytes(4); b != nil {
		return binary.LittleEndian.Uint32(b)
	}
	return 0
}

func (f *fields) u64() uint64 {
	if b := f.bytes(8); b != nil {
		return binary.LittleEndian.Uint64(b)
	}
	return 0
}

// block is one header of the archive.
type block struct {
	kind, flags uint64
	offset      int64 // of the header
	data        int64 // of its data area
	size        int64 // of its data area
	body        fields
	extra       []byte
}

// parse splits the body of a header into the common fields, the fields of its
// type and the extra area.
func (b *block) parse(body []byte) string {
	f := fields{p: body}
	b.kind, b.flags = f.vint(), f.vint()
	var extra, data uint64
	if b.flags&flagExtra != 0 {
		extra = f.vint()
	}
	if b.flags&flagData != 0 {
		data = f.vint()
	}
	if f.bad == "" && data > math.MaxInt64 {
		f.fail("a data size below 2^63")
	}
	if f.bad == "" && extra > uint64(len(f.p)) {
		f.fail("an extra area that fits in the header")
	}
	if f.bad != "" {
		return f.bad
	}
	b.size = int64(data)
	n := len(f.p) - int(extra)
	b.body, b.extra = fields{p: f.p[:n]}, f.p[n:]
	return ""
}

// records calls record for each record of an extra area.
func records(extra []byte, record func(kind uint64, f *fields)) string {
	area := fields{p: extra}
	for len(area.p) > 0 {
		size := area.vint()
		f := fields{p: area.bytes(size)}
		kind := f.vint()
		if area.bad != "" {
			return "an extra record that fits in the extra area"
		}
		if f.bad == "" {
			record(kind, &f)
		}
		if f.bad != "" {
			return f.bad
		}
	}
	return ""
}

func text(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// unixTime and fileTime give the zero time for values outside the years 1 to 9999.
func unixTime(sec int64, nsec int64) time.Time {
	t := time.Unix(sec, nsec).UTC()
	if y := t.Year(); y < 1 || y > 9999 {
		return time.Time{}
	}
	return t
}

// fileTime reads a Windows FILETIME: 100 ns ticks since 1601.
func fileTime(ticks uint64) time.Time {
	const toUnix = 11644473600 // seconds
	return unixTime(int64(ticks/1e7)-toUnix, int64(ticks%1e7)*100)
}

// mainHeader reads the fields and records of the main archive header.
func mainHeader(b *block, h *ArchiveHeader) string {
	f := &b.body
	h.Flags = f.vint()
	h.Volume, h.Solid = h.Flags&0x01 != 0, h.Flags&0x04 != 0
	h.Recovery, h.Locked = h.Flags&0x08 != 0, h.Flags&0x10 != 0
	if h.Flags&0x02 != 0 {
		n := f.vint()
		if f.bad == "" && n > math.MaxInt32 {
			return "a volume number below 2^31"
		}
		h.VolumeNumber = int64(n)
	}
	if f.bad != "" {
		return f.bad
	}
	return records(b.extra, func(kind uint64, f *fields) {
		switch kind {
		case 1: // locator
			flags := f.vint()
			if flags&1 != 0 {
				h.QuickOpenOffset = core.Clamp(f.vint())
			}
			if flags&2 != 0 {
				h.RecoveryOffset = core.Clamp(f.vint())
			}
		case 2: // metadata
			flags := f.vint()
			if flags&1 != 0 {
				name := f.bytes(f.vint())
				if i := strings.IndexByte(string(name), 0); i >= 0 {
					name = name[:i]
				}
				h.OriginalName = text(name)
			}
			switch {
			case flags&2 == 0:
			case flags&4 == 0:
				h.Created = fileTime(f.u64())
			case flags&8 == 0:
				h.Created = unixTime(int64(f.u32()), 0)
			default:
				n := f.u64()
				h.Created = unixTime(int64(n/1e9), int64(n%1e9))
			}
		}
	})
}

// fileHeader reads the fields and records of a file or service header.
func fileHeader(b *block, e *Entry) string {
	f := &b.body
	e.Flags = f.vint()
	unpacked := f.vint()
	e.Attributes = f.vint()
	if e.Flags&fileMtime != 0 {
		e.Modified = unixTime(int64(f.u32()), 0)
	}
	if e.Flags&fileCRC != 0 {
		e.CRC32, e.HasCRC32 = f.u32(), true
	}
	info := f.vint()
	e.HostOS = HostOS(f.vint())
	e.RawName = f.bytes(f.vint())
	if f.bad != "" {
		return f.bad
	}
	e.Name = text(e.RawName)
	e.Version, e.Solid, e.Method = int(info&0x3F), info&0x40 != 0, int(info>>7&7)
	// 128 KiB shifted by bits 10 to 14; version 1 adds thirty-seconds of that.
	e.DictionarySize = 128 << 10 << (info >> 10 & 31)
	if e.Version == 1 {
		e.DictionarySize += e.DictionarySize / 32 * int64(info>>15&31)
	}
	e.PackedSize = b.size
	e.DataOffset, e.HeaderOffset = b.data, b.offset
	e.ContinuesInNextVolume = b.flags&flagToNext != 0
	e.SizeUnknown = e.Flags&fileUnknownSize != 0
	if e.SizeUnknown {
		e.Size = b.size
	} else {
		if unpacked > math.MaxInt64 {
			return "an unpacked size below 2^63"
		}
		e.Size = int64(unpacked)
	}

	bad := records(b.extra, e.record)
	if bad != "" {
		return bad
	}
	if e.IsDir() || e.Redirection != NoRedirection {
		e.Size = 0 // a link's header gives the size of its target
	}
	return ""
}

// record reads one extra record of a file or service header.
func (e *Entry) record(kind uint64, f *fields) {
	switch kind {
	case 1: // encryption
		e.Encrypted = true
	case 2: // hash
		if f.vint() == 0 {
			e.BLAKE2sp = append([]byte(nil), f.bytes(32)...)
		}
	case 3: // times
		e.times(f)
	case 4: // version
		f.vint() // flags
		e.FileVersion = f.vint()
	case 5: // redirection
		e.Redirection = RedirectionType(f.vint())
		e.TargetIsDirectory = f.vint()&1 != 0
		e.LinkTarget = text(f.bytes(f.vint()))
		if e.Redirection == WindowsSymlink || e.Redirection == WindowsJunction {
			e.LinkTarget = strings.ReplaceAll(e.LinkTarget, `\`, "/")
		}
	case 6: // Unix owner
		flags := f.vint()
		if flags&1 != 0 {
			e.UserName = text(f.bytes(f.vint()))
		}
		if flags&2 != 0 {
			e.GroupName = text(f.bytes(f.vint()))
		}
		if flags&4 != 0 {
			e.UID, e.HasUID = f.vint(), true
		}
		if flags&8 != 0 {
			e.GID, e.HasGID = f.vint(), true
		}
	}
}

// times reads a file time record: Unix seconds with optional nanoseconds after
// all of them, or FILETIMEs.
func (e *Entry) times(f *fields) {
	flags := f.vint()
	unix := flags&1 != 0
	present := [...]struct {
		flag uint64
		to   *time.Time
		sec  uint32
	}{{flag: 2, to: &e.Modified}, {flag: 4, to: &e.Created}, {flag: 8, to: &e.Accessed}}
	for i := range present {
		if p := &present[i]; flags&p.flag != 0 {
			if unix {
				p.sec = f.u32()
				*p.to = unixTime(int64(p.sec), 0)
			} else {
				*p.to = fileTime(f.u64())
			}
		}
	}
	if !unix || flags&0x10 == 0 {
		return
	}
	for _, p := range present {
		if flags&p.flag != 0 {
			*p.to = unixTime(int64(p.sec), int64(f.u32()))
		}
	}
}

// truncatedError reports input that ends where more was needed.
func truncatedError(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected, Err: io.ErrUnexpectedEOF}
}

func formatError(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected}
}
