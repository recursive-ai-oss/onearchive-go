package cpio

import (
	"io/fs"
	"time"
)

// Format is one of the forms of cpio.
type Format uint8

// The forms. A Writer takes FormatUnknown as FormatNewc.
const (
	FormatUnknown Format = iota
	FormatNewc           // "070701": hexadecimal fields
	FormatCRC            // "070702": newc with a sum of each file's bytes
	FormatODC            // "070707": octal fields, POSIX
)

// String returns "newc", "crc", "odc" or "unknown".
func (f Format) String() string {
	switch f {
	case FormatNewc:
		return "newc"
	case FormatCRC:
		return "crc"
	case FormatODC:
		return "odc"
	}
	return "unknown"
}

// Type is the kind of an entry.
type Type uint8

// The kinds of entries. A Writer takes zero as TypeReg, or TypeDir when the
// name ends in '/'.
const (
	TypeReg Type = iota + 1
	TypeDir
	TypeSymlink // to Linkname
	TypeChar
	TypeBlock
	TypeFifo
	TypeSocket // read only
	// TypeLink is a hard link. cpio has no such entry: names of one file share
	// Inode and NLink instead, and a Writer refuses this type.
	TypeLink
)

// NoPermissions as UnixMode writes a mode without permission bits, which zero,
// the default mode, does not. A Reader reports a stored mode without
// permission bits as NoPermissions.
const NoPermissions int64 = 1 << 62

// Header describes one entry.
type Header struct {
	// Name is the decoded name: UTF-8 when the stored bytes are valid UTF-8,
	// else Latin-1. It is not sanitised.
	Name string
	// RawName is the name's stored bytes. A Writer stores them when Name is
	// what they decode to, so that an entry read and written again keeps its
	// name byte for byte; otherwise it stores the bytes of Name.
	RawName []byte
	// Linkname is the target of a symbolic link, decoded as Name is, and
	// RawLinkname its stored bytes, used by a Writer as RawName is.
	Linkname    string
	RawLinkname []byte

	// Type is the kind of the entry.
	Type Type
	// Size is the length of the content. It is zero for anything but a regular
	// file.
	Size int64

	// UnixMode holds the permission, set-id and sticky bits. A Writer keeps the
	// low 12 bits and writes zero as 0644 (0755 for a directory, 0777 for a
	// symbolic link); NoPermissions writes none.
	UnixMode int64
	UID, GID int64

	// Modified is the modification time, stored in whole seconds since 1970. A
	// zero Modified is written as 1970-01-01; an earlier time is refused.
	Modified time.Time

	// Inode identifies the file. A Writer numbers an entry with no Inode by its
	// place in the archive, from 1, every entry counted. Names of one file are
	// written with the same Inode, NLink above 1 and, in newc and crc, the
	// content with the last of them only.
	Inode int64
	// NLink is the link count. A Writer writes zero as 2 for a directory and 1
	// otherwise.
	NLink int64
	// DevMajor and DevMinor number a character or block device.
	DevMajor, DevMinor int64
	// FSMajor and FSMinor number the file system the file was on. They tell
	// equal inode numbers apart.
	FSMajor, FSMinor int64
}

// IsDir reports whether the entry is a directory: by its type, or, with no
// type, by a name ending in '/'.
func (h *Header) IsDir() bool { return h.kind() == TypeDir }

func (h *Header) kind() Type {
	if h.Type != 0 {
		return h.Type
	}
	if n := len(h.Name); n > 0 && h.Name[n-1] == '/' {
		return TypeDir
	}
	return TypeReg
}

// Mode returns the type and permissions as an fs.FileMode.
func (h *Header) Mode() fs.FileMode {
	m := fs.FileMode(h.UnixMode & 0o777)
	if h.UnixMode&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if h.UnixMode&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if h.UnixMode&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	switch h.kind() {
	case TypeDir:
		m |= fs.ModeDir
	case TypeSymlink:
		m |= fs.ModeSymlink
	case TypeChar:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case TypeBlock:
		m |= fs.ModeDevice
	case TypeFifo:
		m |= fs.ModeNamedPipe
	case TypeSocket:
		m |= fs.ModeSocket
	}
	return m
}

// The file type bits of a stored mode (POSIX pax, "cpio Interchange Format").
const (
	modeType    = 0o170000
	modeSocket  = 0o140000
	modeSymlink = 0o120000
	modeReg     = 0o100000
	modeBlock   = 0o060000
	modeDir     = 0o040000
	modeChar    = 0o020000
	modeFifo    = 0o010000
)

// typeOf returns the Type of a stored mode, or 0 if its type bits name none.
func typeOf(mode int64) Type {
	switch mode & modeType {
	case modeReg:
		return TypeReg
	case modeDir:
		return TypeDir
	case modeSymlink:
		return TypeSymlink
	case modeChar:
		return TypeChar
	case modeBlock:
		return TypeBlock
	case modeFifo:
		return TypeFifo
	case modeSocket:
		return TypeSocket
	}
	return 0
}

// trailerName is the name of the entry that ends an archive.
const trailerName = "TRAILER!!!"

// The header layouts, after the six bytes of magic.
const (
	magicLen      = 6
	newcHeaderLen = magicLen + 13*8
	odcHeaderLen  = 76
)

// fields are the numbers of a header.
type fields struct {
	ino, mode, uid, gid, nlink, mtime, size int64
	devMajor, devMinor                      int64
	rdevMajor, rdevMinor                    int64
	nameSize, check                         int64
}

// parseFields parses the header b of format f, from its magic on. Every field
// must be all digits.
func parseFields(f Format, b []byte) (h fields, ok bool) {
	ok = true
	pos := magicLen
	number := func(width int, base int64) int64 {
		var v int64
		for _, c := range b[pos : pos+width] {
			d := int64(16)
			switch {
			case c >= '0' && c <= '9':
				d = int64(c - '0')
			case c >= 'A' && c <= 'F':
				d = int64(c-'A') + 10
			case c >= 'a' && c <= 'f':
				d = int64(c-'a') + 10
			}
			if d >= base {
				ok = false
			}
			v = v*base + d
		}
		pos += width
		return v
	}
	if f == FormatODC {
		// Device numbers are one number, the minor in its low 8 bits.
		dev := number(6, 8)
		h.devMajor, h.devMinor = dev>>8, dev&255
		h.ino, h.mode, h.uid, h.gid, h.nlink = number(6, 8), number(6, 8), number(6, 8), number(6, 8), number(6, 8)
		rdev := number(6, 8)
		h.rdevMajor, h.rdevMinor = rdev>>8, rdev&255
		h.mtime = number(11, 8)
		h.nameSize = number(6, 8)
		h.size = number(11, 8)
		return h, ok
	}
	for _, p := range []*int64{&h.ino, &h.mode, &h.uid, &h.gid, &h.nlink, &h.mtime, &h.size,
		&h.devMajor, &h.devMinor, &h.rdevMajor, &h.rdevMinor, &h.nameSize, &h.check} {
		*p = number(8, 16)
	}
	return h, ok
}

func magicOf(b []byte) Format {
	switch string(b) {
	case "070701":
		return FormatNewc
	case "070702":
		return FormatCRC
	case "070707":
		return FormatODC
	}
	return FormatUnknown
}

func headerLen(f Format) int {
	if f == FormatODC {
		return odcHeaderLen
	}
	return newcHeaderLen
}

// padding returns the bytes that follow n bytes: newc and crc align the header
// with its name, and the content, to 4.
func padding(f Format, n int64) int64 {
	if f == FormatODC {
		return 0
	}
	return -n & 3
}

// String returns the name of the value: "file", "directory", "symlink", "char device", "block device", "fifo", "socket" or "hardlink",
// or "unknown" for a value that is none of the constants.
func (t Type) String() string {
	names := [...]string{"file", "directory", "symlink", "char device", "block device", "fifo", "socket", "hardlink"}
	if t >= 1 && int(t)-1 < len(names) {
		return names[t-1]
	}
	return "unknown"
}
