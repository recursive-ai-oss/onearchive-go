package zip

import (
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// Method is a compression method (APPNOTE 4.4.5).
type Method uint16

// The methods this package knows. Any other value is listed by a Reader and can
// be copied raw, but not decoded.
const (
	Store     Method = 0
	Deflate   Method = 8
	Deflate64 Method = 9
	BZip2     Method = 12
	LZMA      Method = 14
	Zstd      Method = 93
	XZ        Method = 95
	PPMd      Method = 98 // variant I
	// AES marks a WinZip AES entry; the compression method is in the extra
	// field and reported by Header.Compression.
	AES Method = 99
)

// String returns the method's name, or its number if it has none here.
func (m Method) String() string {
	switch m {
	case Store:
		return "store"
	case Deflate:
		return "deflate"
	case Deflate64:
		return "deflate64"
	case BZip2:
		return "bzip2"
	case LZMA:
		return "lzma"
	case Zstd:
		return "zstd"
	case XZ:
		return "xz"
	case PPMd:
		return "ppmd"
	case AES:
		return "aes"
	}
	return "method " + strconv.Itoa(int(m))
}

// General purpose bit flags (APPNOTE 4.4.4).
const (
	FlagEncrypted      uint16 = 1 << 0
	FlagDataDescriptor uint16 = 1 << 3
	FlagStrong         uint16 = 1 << 6  // PKWARE strong encryption; unsupported
	FlagUTF8           uint16 = 1 << 11 // name and comment are UTF-8
)

// Encryption says how an entry's data is encrypted.
type Encryption uint8

// The kinds of encryption.
const (
	NoEncryption Encryption = iota
	ZipCrypto               // traditional PKWARE encryption; read only, weak
	AES128                  // WinZip AES
	AES192
	AES256
	OtherEncryption // strong encryption or a malformed AES field
)

// Header describes one entry.
type Header struct {
	// Name is the decoded name, with '/' or '\' as stored. A directory's name
	// ends in a separator. It is not sanitised.
	//
	// A Reader decodes UTF-8 when FlagUTF8 is set, else takes the Info-ZIP
	// Unicode Path field if it matches, else decodes code page 437 or uses the
	// decoder given to WithNameDecoder.
	Name string
	// RawName is the name's stored bytes. Writer.Create and Writer.Add ignore
	// it and encode Name. Writer.CreateRaw writes RawName as it is when not
	// nil, so set it to nil to rename.
	RawName []byte
	// Comment is the decoded entry comment.
	Comment string
	// RawComment is the comment's stored bytes, used by a Writer as RawName is.
	RawComment []byte

	// Method is the compression method as the headers state it. The zero value
	// is Store.
	Method Method
	// Flags holds the general purpose bit flags.
	Flags uint16

	CRC32          uint32
	CompressedSize int64
	Size           int64 // uncompressed

	// Extra is the extra field: from the central directory, or from the local
	// header for an entry found by recovery without a directory.
	Extra []byte

	// Modified is the modification time: from the NTFS field, else the extended
	// timestamp field, else the DOS date and time read as UTC. A Writer takes
	// timestamps only from the header, never from the clock. Where Modified is
	// zero, a Writer writes DOSDate and DOSTime, and 1980-01-01 if those are
	// zero too.
	Modified time.Time
	// Accessed and Created are zero unless an extra field stores them.
	Accessed time.Time
	Created  time.Time
	// DOSDate and DOSTime are the stored MS-DOS date and time. Writer.Create
	// and Writer.Add derive them from a Modified that is not zero, and otherwise
	// write them as given.
	DOSDate uint16
	DOSTime uint16

	// CreatorVersion is "version made by"; its high byte is the host system.
	// Zero lets Create and Add choose Unix.
	CreatorVersion uint16
	// ReaderVersion is "version needed to extract". When zero a Writer picks
	// the value the method and layout need.
	ReaderVersion uint16
	InternalAttrs uint16
	ExternalAttrs uint32
}

// IsDir reports whether the entry is a directory: its name ends in a separator.
func (h *Header) IsDir() bool {
	return strings.HasSuffix(h.Name, "/") || strings.HasSuffix(h.Name, "\\")
}

// Mode returns the entry's file type and permissions, from the Unix mode or the
// MS-DOS attributes in ExternalAttrs according to CreatorVersion. The Unix mode
// is used for the Unix and OS X hosts when it is not zero; otherwise the result
// is 0755 for a directory, 0444 for a read-only file and 0644 for any other. A
// name ending in a separator always gives a directory.
func (h *Header) Mode() fs.FileMode {
	var mode fs.FileMode
	host := h.CreatorVersion >> 8
	if st := h.ExternalAttrs >> 16; (host == hostUnix || host == hostOSX) && st != 0 {
		mode = unixMode(st)
	} else {
		switch {
		case h.ExternalAttrs&dosDirectory != 0:
			mode = fs.ModeDir | 0o755
		case h.ExternalAttrs&dosReadOnly != 0:
			mode = 0o444
		default:
			mode = 0o644
		}
	}
	if h.IsDir() && !mode.IsDir() {
		mode = fs.ModeDir | mode.Perm() | 0o111
	}
	return mode
}

// SetMode stores mode in ExternalAttrs as a Unix mode and sets the host system
// in CreatorVersion to Unix. A symbolic link's data is its target.
func (h *Header) SetMode(mode fs.FileMode) {
	version := h.CreatorVersion & 0xff
	if version == 0 {
		version = specVersion
	}
	h.CreatorVersion = hostUnix<<8 | version
	h.ExternalAttrs = statMode(mode) << 16
	if mode.IsDir() {
		h.ExternalAttrs |= dosDirectory
	}
}

// Host systems (APPNOTE 4.4.2) and MS-DOS attributes (4.4.15).
const (
	hostUnix = 3
	hostOSX  = 19

	specVersion = 63 // "version made by": APPNOTE 6.3

	dosReadOnly  = 0x01
	dosDirectory = 0x10
)

// The bits of a Unix st_mode.
const (
	stType    = 0o170000
	stSocket  = 0o140000
	stSymlink = 0o120000
	stRegular = 0o100000
	stBlock   = 0o060000
	stDir     = 0o040000
	stChar    = 0o020000
	stFIFO    = 0o010000
	stSetuid  = 0o4000
	stSetgid  = 0o2000
	stSticky  = 0o1000
)

var fileTypes = [...]struct {
	unix uint32
	mode fs.FileMode
}{
	{stSocket, fs.ModeSocket},
	{stSymlink, fs.ModeSymlink},
	{stBlock, fs.ModeDevice},
	{stDir, fs.ModeDir},
	{stChar, fs.ModeDevice | fs.ModeCharDevice},
	{stFIFO, fs.ModeNamedPipe},
}

var specialBits = [...]struct {
	unix uint32
	mode fs.FileMode
}{{stSetuid, fs.ModeSetuid}, {stSetgid, fs.ModeSetgid}, {stSticky, fs.ModeSticky}}

func unixMode(st uint32) fs.FileMode {
	mode := fs.FileMode(st & 0o777)
	for _, t := range fileTypes {
		if st&stType == t.unix {
			mode |= t.mode
		}
	}
	for _, b := range specialBits {
		if st&b.unix != 0 {
			mode |= b.mode
		}
	}
	return mode
}

func statMode(mode fs.FileMode) uint32 {
	st := uint32(mode.Perm())
	typ := uint32(stRegular)
	for _, t := range fileTypes {
		if mode&fs.ModeType == t.mode {
			typ = t.unix
		}
	}
	for _, b := range specialBits {
		if mode&b.mode != 0 {
			st |= b.unix
		}
	}
	return st | typ
}

// Encryption reports how the entry is encrypted.
func (h *Header) Encryption() Encryption {
	switch {
	case h.Flags&FlagEncrypted == 0 && h.Method != AES:
		return NoEncryption
	case h.Flags&FlagStrong != 0:
		return OtherEncryption
	case h.Method != AES:
		return ZipCrypto
	}
	if f, ok := parseAES(h.Extra); ok {
		return AES128 + Encryption(f.strength-1)
	}
	return OtherEncryption
}

// Compression returns the method that compresses the data: Method, or for a
// WinZip AES entry the method stored in its extra field.
func (h *Header) Compression() Method {
	if h.Method == AES {
		if f, ok := parseAES(h.Extra); ok {
			return f.method
		}
	}
	return h.Method
}

// AEVersion returns the version of a WinZip AES entry: 1 for AE-1, which stores
// the CRC-32, or 2 for AE-2, which stores zero instead. It returns 0 for an
// entry that is not AES encrypted or whose AES field is malformed.
func (h *Header) AEVersion() int {
	if h.Method != AES {
		return 0
	}
	f, _ := parseAES(h.Extra)
	return int(f.version)
}

// String returns the name of the value: "none", "ZipCrypto", "AES-128", "AES-192", "AES-256" or "other",
// or "unknown" for a value that is none of the constants.
func (e Encryption) String() string {
	names := [...]string{"none", "ZipCrypto", "AES-128", "AES-192", "AES-256", "other"}
	if int(e) < len(names) {
		return names[e]
	}
	return "unknown"
}
