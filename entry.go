package onearchive

import (
	"context"
	"io"
	"io/fs"
	"time"
)

// EntryType says what an Entry is.
type EntryType uint8

// The types of entries. A hard link is a second name for a file earlier in the
// archive.
const (
	TypeFile EntryType = iota
	TypeDir
	TypeSymlink
	TypeHardlink
	TypeCharDevice
	TypeBlockDevice
	TypeFifo
	TypeSocket
)

// String returns "file", "directory", "symlink", "hardlink", "char device",
// "block device", "fifo" or "socket".
func (t EntryType) String() string {
	switch t {
	case TypeFile:
		return "file"
	case TypeDir:
		return "directory"
	case TypeSymlink:
		return "symlink"
	case TypeHardlink:
		return "hardlink"
	case TypeCharDevice:
		return "char device"
	case TypeBlockDevice:
		return "block device"
	case TypeFifo:
		return "fifo"
	case TypeSocket:
		return "socket"
	}
	return "unknown"
}

// Entry is an entry of an archive, with what the formats have in common. It is
// what an Archive reads and what a Writer is given.
type Entry struct {
	// Name is the name as stored, decoded, without the separator that ends a
	// directory's name. It is not sanitised: it may be absolute or hold "..".
	// In a compound file it is the escaped path (cfb.Entry.SafeName of each
	// component), joined by '/'.
	Name string
	Type EntryType
	// Linkname is the target of a symbolic or hard link, as stored.
	Linkname string
	// Size is the length of the content; -1 if it is known only once the
	// content has been read, as for a single compressed file.
	Size int64
	// Mode is the file type and permissions. HasMode reports that the archive
	// stores them; without it the permissions are a placeholder, which
	// extraction does not apply.
	Mode    fs.FileMode
	HasMode bool
	// Modified, Accessed and Changed (the last change of the file's status)
	// are zero if not stored.
	Modified, Accessed, Changed time.Time
	// UID, GID, Uname and Gname are the owner, where the format records one.
	// Extraction does not apply them.
	UID, GID     int64
	Uname, Gname string
	// DevMajor and DevMinor number a device.
	DevMajor, DevMinor int64
	// Damaged reports that recovery found something wrong with the entry.
	Damaged bool

	open func(context.Context) (io.ReadCloser, error)
	sys  any

	// What Writer.Copy needs besides sys.
	from      *Archive
	globals   map[string]string // pax global records in force
	cfb       *cfbPlace
	encrypted bool // the content of a 7z entry is
	links     int  // names of a cpio file that a stream gives after this one

	sparse bool
	copied bool     // a hard link that stands for a copy of its target
	data   []region // of a sparse file
}

// region is a range of a sparse file that holds data.
type region struct{ offset, length int64 }

// IsDir reports whether the entry is a directory.
func (e *Entry) IsDir() bool { return e.Type == TypeDir }

// Sys returns the entry of the format's own package: a *tar.Entry, a
// *zip.Entry (a *zip.Header for a zip read from a stream), a *cfb.Entry, a
// *cpio.Entry, an *ar.Entry, an *iso9660.Entry, a *cab.Entry, a *rar.Entry or a *sevenzip.Entry. It
// is nil for a single compressed file.
func (e *Entry) Sys() any { return e.sys }

// Open returns the content of a file. Other entries have none, and give an
// empty reader or whatever their format stores.
//
// Where the archive can be read at any offset, any entry can be opened at any
// time. In a compressed archive, opening an entry the iteration has left, or
// opening one again, decompresses the archive anew up to it. Read forward only,
// as by NewStreamReader, only the entry the iteration is on can be opened,
// once. The caller closes the result.
//
// For an entry of a zip, 7z archive or cabinet, other than a zip read forward
// only, Close may be called while a Read is running: it does not wait, and that
// Read may still give data or an error. A second Close does nothing and returns
// nil, and a Read after Close returns an error matching fs.ErrClosed.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads fail with ctx's error once ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.open == nil {
		return nil, &UnsupportedError{Entry: e.Name, Feature: "content of an Entry that no Archive returned"}
	}
	return e.open(ctx)
}

// contextReader fails reads once its context is done.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func streamedPast(format, entry string) error {
	return &UnsupportedError{Format: format, Entry: entry,
		Feature: "reading an entry again, or after the next one, from a stream"}
}

// unixMode gives the permission, set-id and sticky bits of e as the formats of
// Unix store them: 0 for their default, or none if e stores that it has none.
func unixMode(e *Entry, none int64) int64 {
	m := int64(e.Mode.Perm())
	if e.Mode&fs.ModeSetuid != 0 {
		m |= 0o4000
	}
	if e.Mode&fs.ModeSetgid != 0 {
		m |= 0o2000
	}
	if e.Mode&fs.ModeSticky != 0 {
		m |= 0o1000
	}
	if m == 0 && e.HasMode {
		return none
	}
	return m
}
