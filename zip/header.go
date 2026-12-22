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
	LZMA      Method = 14 // read only
	Zstd      Method = 93
	XZ        Method = 95 // read only
	PPMd      Method = 98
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
	ZipCrypto               // traditional PKWARE encryption; read only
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
	// timestamps only from the header, never from the clock; a zero Modified is
	// written as 1980-01-01.
	Modified time.Time
	// Accessed and Created are zero unless an extra field stores them.
	Accessed time.Time
	Created  time.Time
	// DOSDate and DOSTime are the stored MS-DOS date and time. Writer.Create
	// and Writer.Add derive them from Modified.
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
// MS-DOS attributes in ExternalAttrs according to CreatorVersion.
func (h *Header) Mode() fs.FileMode {
	return 0 // filled in with the reader
}

// SetMode stores mode in ExternalAttrs as a Unix mode and sets the host system
// in CreatorVersion to Unix. A symbolic link's data is its target.
func (h *Header) SetMode(mode fs.FileMode) {
	// filled in with the writer
}

// Encryption reports how the entry is encrypted.
func (h *Header) Encryption() Encryption {
	return NoEncryption // filled in with the reader
}

// Compression returns the method that compresses the data: Method, or for a
// WinZip AES entry the method stored in its extra field.
func (h *Header) Compression() Method {
	return h.Method // the AES case is filled in with the reader
}
