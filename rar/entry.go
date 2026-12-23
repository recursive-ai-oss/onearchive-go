package rar

import (
	"io"
	"io/fs"
	"time"
)

// HostOS is the system an entry was archived on.
type HostOS uint64

// The hosts the format knows.
const (
	Windows HostOS = 0
	Unix    HostOS = 1
)

// RedirectionType says what kind of link an entry is.
type RedirectionType uint64

// The redirections.
const (
	NoRedirection   RedirectionType = 0
	UnixSymlink     RedirectionType = 1
	WindowsSymlink  RedirectionType = 2
	WindowsJunction RedirectionType = 3
	HardLink        RedirectionType = 4
	FileCopy        RedirectionType = 5 // stored as a reference to an identical file
)

// ArchiveHeader is what the main header and the comment say.
type ArchiveHeader struct {
	Flags        uint64 // the archive flags as stored
	Volume       bool   // part of a multi-volume set
	Solid        bool
	Recovery     bool // a recovery record is present
	Locked       bool
	VolumeNumber int64 // 0 for the first volume

	SignatureOffset int64 // the size of a self-extracting module in front

	// The locator record, offsets from the main header; 0 if absent.
	QuickOpenOffset, RecoveryOffset int64

	// The metadata record: the name the archive was made with and when. Empty
	// and zero if absent.
	OriginalName string
	Created      time.Time

	// Comment is the archive comment. HasComment tells an empty one from none.
	Comment    string
	HasComment bool
}

// Entry is one file, directory or link. It must not be changed.
type Entry struct {
	// Name is the stored name, with '/' as the separator; bytes that are not
	// UTF-8 become U+FFFD. It is not sanitised. A '\' is part of the name.
	Name    string
	RawName []byte

	// Size is the content's size; 0 for directories and links. When
	// SizeUnknown is set it is only what the first volume holds.
	Size        int64
	SizeUnknown bool
	PackedSize  int64 // bytes of data in the volume where the entry starts

	Flags      uint64 // the file flags as stored
	Attributes uint64 // of the host system
	HostOS     HostOS

	// The compression information: Method 0 is stored, 1 to 5 are compressed
	// and cannot be read.
	Method         int
	Version        int // of the compression algorithm
	Solid          bool
	DictionarySize int64

	Encrypted             bool
	ContinuesInNextVolume bool
	FirstVolume           int // the volume the entry starts in, 0 for the first

	Redirection RedirectionType
	// LinkTarget is the target of a link, with '\' turned into '/' for Windows
	// symbolic links and junctions.
	LinkTarget        string
	TargetIsDirectory bool

	// Times are zero when not stored.
	Modified, Accessed, Created time.Time

	CRC32       uint32 // meaningful if HasCRC32
	HasCRC32    bool
	BLAKE2sp    []byte // the 32-byte hash, or nil
	FileVersion uint64 // 0 if not a versioned file

	// The Unix owner record.
	UserName, GroupName string
	UID, GID            uint64
	HasUID, HasGID      bool

	// Offsets in the volume where the entry starts.
	HeaderOffset, DataOffset int64

	r      *Reader
	volume int // the volume of this header
	// Set if the data is whole in a source that can be read in any order.
	ra   io.ReaderAt
	base int64
}

// IsDir reports whether the entry is a directory.
func (e *Entry) IsDir() bool { return e.Flags&fileDirectory != 0 }

// IsStored reports whether the content is stored without compression.
func (e *Entry) IsStored() bool { return e.Method == 0 }

// Mode returns the file type and permissions. For the Unix host they come from
// Attributes; otherwise they are 0755 for a directory, 0444 for a read-only file
// and 0644 for any other. Symbolic links and junctions have fs.ModeSymlink.
func (e *Entry) Mode() fs.FileMode {
	var mode fs.FileMode
	switch {
	case e.HostOS == Unix:
		mode = fs.FileMode(e.Attributes & 0o777)
		if e.Attributes&0o4000 != 0 {
			mode |= fs.ModeSetuid
		}
		if e.Attributes&0o2000 != 0 {
			mode |= fs.ModeSetgid
		}
		if e.Attributes&0o1000 != 0 {
			mode |= fs.ModeSticky
		}
	case e.IsDir():
		mode = 0o755
	case e.Attributes&1 != 0: // the MS-DOS read-only bit
		mode = 0o444
	default:
		mode = 0o644
	}
	switch {
	case e.Redirection >= UnixSymlink && e.Redirection <= WindowsJunction:
		mode |= fs.ModeSymlink
	case e.IsDir():
		mode |= fs.ModeDir
	}
	return mode
}

// String returns the name of the value: "Windows" or "Unix",
// or "unknown" for a value that is none of the constants.
func (h HostOS) String() string {
	names := [...]string{"Windows", "Unix"}
	if int(h) < len(names) {
		return names[h]
	}
	return "unknown"
}

// String returns the name of the value: "none", "Unix symlink", "Windows symlink", "Windows junction", "hardlink" or "file copy",
// or "unknown" for a value that is none of the constants.
func (t RedirectionType) String() string {
	names := [...]string{"none", "Unix symlink", "Windows symlink", "Windows junction", "hardlink", "file copy"}
	if int(t) < len(names) {
		return names[t]
	}
	return "unknown"
}
