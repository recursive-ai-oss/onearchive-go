package iso9660

import (
	"io/fs"
	"time"
)

// Type is the kind of an entry.
type Type uint8

// The kinds of entries. A Writer takes zero as TypeReg, or TypeDir when the
// name ends in '/'. All but TypeReg, TypeDir and TypeLink need Rock Ridge.
const (
	TypeReg     Type = iota + 1
	TypeDir          // a directory
	TypeSymlink      // to Linkname
	TypeChar         // a character device
	TypeBlock        // a block device
	TypeFifo         // a named pipe
	TypeSocket       // a socket
	// TypeLink is another name of the file Linkname, written before it. It is
	// only written: a Reader reports the names of one file as files that share
	// their extents.
	TypeLink
)

// NoPermissions as UnixMode writes a mode without permission bits, which zero,
// the default mode, does not. A Reader reports a stored mode without
// permission bits as NoPermissions.
const NoPermissions int64 = 1 << 62

// Header describes one entry.
type Header struct {
	// Name is the path from the root, with '/' between components and none in
	// front or behind. It is not sanitised. A Reader decodes each component as
	// UTF-8 when its stored bytes are valid UTF-8, else as Latin-1, or from
	// UCS-2 for a Joliet tree.
	Name string
	// RawName is the path's stored bytes, nil for a Joliet tree. A Writer
	// stores a component's bytes from it when that component of Name is what
	// they decode to, so that an entry read and written again keeps its name
	// byte for byte; otherwise it stores the bytes of Name.
	RawName []byte
	// Linkname is the target of a symbolic link, decoded as Name is, and
	// RawLinkname its stored bytes, used by a Writer as RawName is. For
	// TypeLink, Linkname is the Name of the file.
	Linkname    string
	RawLinkname []byte

	// Type is the kind of the entry.
	Type Type
	// Size is the length of the content. It is zero for anything but a regular
	// file.
	Size int64

	// UnixMode holds the permission, set-id and sticky bits, which only Rock
	// Ridge stores. A Writer keeps the low 12 bits and writes zero as 0644
	// (0755 for a directory, 0777 for a symbolic link); NoPermissions writes
	// none. A Reader without Rock Ridge leaves it zero.
	UnixMode int64
	UID, GID int64

	// Modified is the modification time. A Writer writes a zero Modified as
	// its default time.
	Modified time.Time
	// Accessed and Changed are zero unless stored, which only Rock Ridge does.
	Accessed time.Time
	Changed  time.Time

	// DevMajor and DevMinor number a character or block device.
	DevMajor, DevMinor int64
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

// Volume is what an image says about itself. A Writer takes the identifiers and
// the two dates and ignores the rest.
type Volume struct {
	VolumeID      string // at most 32 bytes; a Writer's default is "CDROM"
	VolumeSetID   string // at most 128 bytes
	SystemID      string // at most 32 bytes
	PublisherID   string // at most 128 bytes
	PreparerID    string // at most 128 bytes
	ApplicationID string // at most 128 bytes
	// Created and Modified are zero when not specified.
	Created, Modified time.Time

	// Blocks is the size of the volume in blocks of 2048 bytes.
	Blocks int64
	// Joliet says that there is a Joliet tree, of level JolietLevel (1 to 3).
	Joliet      bool
	JolietLevel int
	// RockRidge says that the primary tree carries Rock Ridge entries, and
	// Extensions names the extensions the image declares.
	RockRidge  bool
	Extensions []string
	// BootCatalog is the block of an El Torito boot catalog, 0 if none.
	BootCatalog int64
}

// Tree is one of the directory trees of an image.
type Tree uint8

// The trees. TreeAuto reads the primary tree when it has Rock Ridge entries,
// else the Joliet tree when there is one, else the primary tree.
const (
	TreeAuto Tree = iota
	TreePrimary
	TreeJoliet
)

// String returns "auto", "primary" or "joliet".
func (t Tree) String() string {
	switch t {
	case TreePrimary:
		return "primary"
	case TreeJoliet:
		return "joliet"
	}
	return "auto"
}

// Extent is a run of a file's content.
type Extent struct {
	Block  int64 // the block it starts at, past any extended attribute record
	Length int64 // in bytes
}

const (
	sectorSize = 2048
	// The volume descriptors start after the system area (ECMA-119 6.2.1).
	firstDescriptor = 16

	// The flags of a directory record (ECMA-119 9.1.6).
	flagDirectory   = 0x02
	flagMultiExtent = 0x80

	// The file type bits of a PX mode (IEEE P1282 4.1.1).
	modeType    = 0o170000
	modeSocket  = 0o140000
	modeSymlink = 0o120000
	modeReg     = 0o100000
	modeBlock   = 0o060000
	modeDir     = 0o040000
	modeChar    = 0o020000
	modeFifo    = 0o010000
)

// String returns the name of the value: "file", "directory", "symlink", "char device", "block device", "fifo", "socket" or "hardlink",
// or "unknown" for a value that is none of the constants.
func (t Type) String() string {
	names := [...]string{"file", "directory", "symlink", "char device", "block device", "fifo", "socket", "hardlink"}
	if t >= 1 && int(t)-1 < len(names) {
		return names[t-1]
	}
	return "unknown"
}
