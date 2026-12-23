package tar

import (
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// Type is the type flag of a header. A Reader reports any stored value; those
// not listed here are regular files (POSIX pax, "ustar Interchange Format").
type Type byte

// The types of entries. A Reader reports a stored NUL flag as TypeReg.
const (
	TypeReg        Type = '0'
	TypeLink       Type = '1' // hard link to Linkname
	TypeSymlink    Type = '2'
	TypeChar       Type = '3'
	TypeBlock      Type = '4'
	TypeDir        Type = '5'
	TypeFifo       Type = '6'
	TypeContiguous Type = '7' // a regular file
	TypeGNUDumpDir Type = 'D' // a directory with a listing, which is not reported
	TypeGNUSparse  Type = 'S' // a regular file with holes, old GNU form
)

// NoPermissions, as a UnixMode, stands for a mode of zero, which the field's
// zero value does not: that is written as the default mode. A Reader reports a
// stored mode of zero as NoPermissions, so that it is written back as it was.
const NoPermissions int64 = 1 << 62

// Format is the dialect of a header.
type Format uint8

// The dialects. A Writer writes FormatPAX and FormatUSTAR.
const (
	FormatUnknown Format = iota
	FormatV7
	FormatUSTAR
	FormatPAX
	FormatGNU
)

// String returns "v7", "ustar", "pax", "gnu" or "unknown".
func (f Format) String() string {
	switch f {
	case FormatV7:
		return "v7"
	case FormatUSTAR:
		return "ustar"
	case FormatPAX:
		return "pax"
	case FormatGNU:
		return "gnu"
	}
	return "unknown"
}

// SparseFormat is how a sparse file records its holes.
type SparseFormat uint8

// The sparse forms of GNU tar.
const (
	NotSparse SparseFormat = iota
	SparseOldGNU
	SparsePAX00
	SparsePAX01
	SparsePAX10
)

// String returns "none", "old-gnu", "pax-0.0", "pax-0.1" or "pax-1.0".
func (s SparseFormat) String() string {
	switch s {
	case NotSparse:
		return "none"
	case SparseOldGNU:
		return "old-gnu"
	case SparsePAX00:
		return "pax-0.0"
	case SparsePAX01:
		return "pax-0.1"
	case SparsePAX10:
		return "pax-1.0"
	}
	return "sparse format " + strconv.Itoa(int(s))
}

// SparseRegion is a range of a sparse file that holds data. Everything outside
// the regions is a hole and reads as zeros.
type SparseRegion struct {
	Offset, Length int64
}

// Header describes one entry.
type Header struct {
	// Name is the decoded name, with '/' separators as stored: UTF-8 when the
	// stored bytes are valid UTF-8, else Latin-1. It is not sanitised. A
	// directory's name normally ends in '/'; a Writer adds it when missing.
	Name string
	// RawName is the name's stored bytes. A Writer stores them when Name is
	// what they decode to, so that an entry read and written again keeps its
	// name byte for byte; otherwise it stores the bytes of Name.
	RawName []byte
	// Linkname is the target of a hard or symbolic link, decoded as Name is.
	Linkname string
	// RawLinkname is the target's stored bytes, used by a Writer as RawName is.
	RawLinkname []byte

	// Type is the type flag. A Writer takes zero as TypeReg, or TypeDir when
	// Name ends in '/'.
	Type Type
	// Size is the length of the content, holes included. It is zero for
	// anything but a regular file.
	Size int64

	// UnixMode holds the permission, set-id and sticky bits as stored. A
	// Writer keeps the low 12 bits, and writes zero as 0644 (0755 for a
	// directory, 0777 for a symbolic link); NoPermissions writes 0.
	UnixMode int64
	UID, GID int64
	Uname    string
	Gname    string

	// Modified is the modification time. A Writer takes times only from the
	// header; a zero Modified is written as 1970-01-01.
	Modified time.Time
	// Accessed and Changed are zero unless stored (pax and GNU). A Writer
	// stores them in pax records and drops them in ustar.
	Accessed time.Time
	Changed  time.Time

	// DevMajor and DevMinor number a character or block device.
	DevMajor, DevMinor int64

	// PaxRecords holds the records of the entry's own pax extended headers. A
	// Reader gives all of them, those reflected in other fields included; an
	// empty value removes the key from the global records.
	//
	// A Writer writes them as pax records, skipping empty values and the keys
	// it derives from the header itself (path, linkpath, size, uid, gid,
	// uname, gname, mtime, atime, ctime, charset, hdrcharset and GNU.sparse.*).
	// ustar cannot hold any other.
	PaxRecords map[string]string
}

// IsDir reports whether the entry is a directory: by its type, or as a regular
// file whose name ends in '/'.
func (h *Header) IsDir() bool {
	switch h.Type {
	case TypeDir, TypeGNUDumpDir:
		return true
	case TypeLink, TypeSymlink, TypeChar, TypeBlock, TypeFifo:
		return false
	}
	return strings.HasSuffix(h.Name, "/")
}

// Mode returns the entry's file type and permissions. A hard link has the mode
// of a regular file; Type tells it apart.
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
	switch {
	case h.IsDir():
		m |= fs.ModeDir
	case h.Type == TypeSymlink:
		m |= fs.ModeSymlink
	case h.Type == TypeChar:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case h.Type == TypeBlock:
		m |= fs.ModeDevice
	case h.Type == TypeFifo:
		m |= fs.ModeNamedPipe
	}
	return m
}

// SetMode sets UnixMode and Type from mode. Sockets and irregular files have no
// tar type and become regular files.
func (h *Header) SetMode(mode fs.FileMode) {
	h.UnixMode = int64(mode.Perm())
	if mode&fs.ModeSetuid != 0 {
		h.UnixMode |= 0o4000
	}
	if mode&fs.ModeSetgid != 0 {
		h.UnixMode |= 0o2000
	}
	if mode&fs.ModeSticky != 0 {
		h.UnixMode |= 0o1000
	}
	if h.UnixMode == 0 {
		h.UnixMode = NoPermissions
	}
	switch {
	case mode&fs.ModeDir != 0:
		h.Type = TypeDir
	case mode&fs.ModeSymlink != 0:
		h.Type = TypeSymlink
	case mode&fs.ModeCharDevice != 0:
		h.Type = TypeChar
	case mode&fs.ModeDevice != 0:
		h.Type = TypeBlock
	case mode&fs.ModeNamedPipe != 0:
		h.Type = TypeFifo
	default:
		h.Type = TypeReg
	}
}

// String returns the name of the type, such as "file" or "hardlink", or
// "unknown" for a type byte that is none of the constants.
func (t Type) String() string {
	switch t {
	case TypeReg:
		return "file"
	case TypeLink:
		return "hardlink"
	case TypeSymlink:
		return "symlink"
	case TypeChar:
		return "char device"
	case TypeBlock:
		return "block device"
	case TypeDir:
		return "directory"
	case TypeFifo:
		return "fifo"
	case TypeContiguous:
		return "contiguous file"
	case TypeGNUDumpDir:
		return "GNU dump directory"
	case TypeGNUSparse:
		return "GNU sparse file"
	}
	return "unknown"
}
