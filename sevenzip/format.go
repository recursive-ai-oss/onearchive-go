package sevenzip

import (
	"io/fs"
	"math"
	"strconv"
	"time"
)

// Method is a coder's ID (Methods.txt): its bytes read as a big-endian number.
type Method uint64

// The coder IDs this package knows. Copy to Zstandard are compression methods
// a Writer can be given; BCJ2 is recognised only.
const (
	Copy      Method = 0x00
	Delta     Method = 0x03
	LZMA2     Method = 0x21
	LZMA      Method = 0x030101
	PPMd      Method = 0x030401
	Deflate   Method = 0x040108
	Deflate64 Method = 0x040109
	BZip2     Method = 0x040202
	// Zstandard is an external codec, which standard 7-Zip builds cannot read.
	// Its ID is 04 F7 11 01. Some writers have stored it without the leading
	// byte, as F7 11 01: a Reader decodes that too, and a Writer never writes it.
	Zstandard Method = 0x04F71101
	AES       Method = 0x06F10701 // AES-256 with SHA-256 key derivation

	BCJX86      Method = 0x03030103
	BCJ2        Method = 0x0303011B
	BCJPowerPC  Method = 0x03030205
	BCJIA64     Method = 0x03030401
	BCJARM      Method = 0x03030501
	BCJARMThumb Method = 0x03030701
	BCJSPARC    Method = 0x03030805
	BCJARM64    Method = 0x0A
	BCJRISCV    Method = 0x0B
)

// String returns the method's name, or "method " and the ID in hexadecimal.
func (m Method) String() string {
	switch m {
	case Copy:
		return "Copy"
	case Delta:
		return "Delta"
	case LZMA2:
		return "LZMA2"
	case LZMA:
		return "LZMA"
	case PPMd:
		return "PPMd"
	case Deflate:
		return "Deflate"
	case Deflate64:
		return "Deflate64"
	case BZip2:
		return "BZip2"
	case Zstandard, zstandardShort:
		return "Zstandard"
	case AES:
		return "7zAES"
	case BCJX86, 0x04:
		return "BCJ"
	case BCJ2:
		return "BCJ2"
	case BCJPowerPC, 0x05:
		return "PPC"
	case BCJIA64, 0x06:
		return "IA64"
	case BCJARM, 0x07:
		return "ARM"
	case BCJARMThumb, 0x08:
		return "ARMT"
	case BCJSPARC, 0x09:
		return "SPARC"
	case BCJARM64:
		return "ARM64"
	case BCJRISCV:
		return "RISCV"
	}
	return "method " + strconv.FormatUint(uint64(m), 16)
}

// appendID appends the bytes of m's ID; Copy is the single byte 0.
func (m Method) appendID(dst []byte) []byte {
	n := 1
	for v := m >> 8; v != 0; v >>= 8 {
		n++
	}
	for i := n - 1; i >= 0; i-- {
		dst = append(dst, byte(m>>(8*i)))
	}
	return dst
}

// zstandardShort is the Zstandard ID without its leading byte, which some
// writers use.
const zstandardShort Method = 0xF71101

// The property IDs of 7zFormat.txt.
const (
	idEnd = iota
	idHeader
	idArchiveProperties
	idAdditionalStreamsInfo
	idMainStreamsInfo
	idFilesInfo
	idPackInfo
	idUnpackInfo
	idSubStreamsInfo
	idSize
	idCRC
	idFolder
	idCodersUnpackSize
	idNumUnpackStream
	idEmptyStream
	idEmptyFile
	idAnti
	idName
	idCTime
	idATime
	idMTime
	idWinAttributes
	idComment
	idEncodedHeader
	idStartPos
	idDummy
)

const (
	signature       = "7z\xbc\xaf\x27\x1c"
	signatureSize   = 32
	maxStreams      = 64 // in or out streams of one folder
	maxHeaderLevels = 4  // encoded headers within encoded headers
)

// Windows file attributes, and the bit that says the high 16 bits are a Unix
// st_mode.
const (
	attrDirectory = 0x10
	attrArchive   = 0x20
	attrUnix      = 0x8000
)

// The file type bits of st_mode.
const (
	modeType    = 0xF000
	modeSocket  = 0xC000
	modeSymlink = 0xA000
	modeRegular = 0x8000
	modeBlock   = 0x6000
	modeDir     = 0x4000
	modeChar    = 0x2000
	modeFifo    = 0x1000
)

// Type is the kind of an entry.
type Type uint8

// The kinds of entry. A Writer writes files, directories and symbolic links.
const (
	TypeFile Type = iota
	TypeDir
	TypeSymlink
	TypeHardlink // 7z cannot hold hard links
	TypeChar
	TypeBlock
	TypeFifo
	TypeSocket
)

// String returns "file", "directory", "symlink" and so on.
func (t Type) String() string {
	switch t {
	case TypeFile:
		return "file"
	case TypeDir:
		return "directory"
	case TypeSymlink:
		return "symlink"
	case TypeHardlink:
		return "hardlink"
	case TypeChar:
		return "character device"
	case TypeBlock:
		return "block device"
	case TypeFifo:
		return "FIFO"
	case TypeSocket:
		return "socket"
	}
	return "type " + strconv.Itoa(int(t))
}

// Header is what an archive records about an entry.
type Header struct {
	// Name is the path of the entry, with '/' between components, exactly as
	// stored. It is not checked or cleaned.
	Name string
	// RawName is Name as stored, in UTF-16LE, without the terminating zero. A
	// Writer stores RawName while Name is still its decoding, so that reading
	// and rewriting keeps names that are not valid UTF-16.
	RawName []byte
	Type    Type
	// Size is the length of the content: a file's bytes, a symbolic link's
	// target; 0 for a directory. A Writer takes exactly this much content.
	Size int64
	// Linkname is the target of a symbolic link. A Reader leaves it empty when
	// the target is encrypted and the password is missing or wrong, or uses a
	// method that cannot be decoded; opening the entry then says which.
	Linkname string

	// UnixMode holds the permission bits, with setuid, setgid and sticky
	// (0o7777). HasMode tells a stored mode of 0 from none; a Writer records a
	// mode if HasMode is set or UnixMode is not 0.
	UnixMode uint32
	HasMode  bool
	// Attributes are the Windows file attributes, stored as they are when
	// HasAttributes is set; a Writer otherwise derives them from Type and the
	// mode. Bit 0x8000 says that the high 16 bits are a Unix st_mode.
	Attributes    uint32
	HasAttributes bool

	// The times are zero when not stored. They are kept to 100 ns and must not
	// be before 1601.
	Modified time.Time
	Accessed time.Time
	Created  time.Time
}

// Mode returns the entry's permissions and type as an fs.FileMode. Without a
// stored mode the permissions are 0.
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
	switch h.Type {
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

// The 100 ns ticks of a Windows FILETIME count from 1601-01-01 UTC.
const epochSeconds = 11644473600

func fromFiletime(v uint64) time.Time {
	return time.Unix(int64(v/1e7)-epochSeconds, int64(v%1e7)*100).UTC()
}

func toFiletime(t time.Time) (uint64, bool) {
	s := t.Unix()
	if s < -epochSeconds || s >= math.MaxUint64/10_000_000-epochSeconds {
		return 0, false
	}
	return uint64(s+epochSeconds)*1e7 + uint64(t.Nanosecond()/100), true
}

// Coder is one step of a folder's decoding.
type Coder struct {
	Method     Method
	NumIn      int // streams it reads when decoding
	NumOut     int // streams it produces
	Properties []byte
}

// BindPair feeds output stream Out to input stream In. Streams are numbered
// through the coders of a folder in order.
type BindPair struct{ In, Out int }

// Folder is one unit of compression: a graph of coders, the packed streams it
// reads and the files its output is cut into.
type Folder struct {
	Coders    []Coder
	BindPairs []BindPair
	// PackedStreams lists the input streams that read packed data, in the order
	// of that data.
	PackedStreams []int
	UnpackSizes   []int64 // of every output stream
	MainOutStream int     // the output that is not bound: the content
	UnpackSize    int64   // UnpackSizes[MainOutStream]
	CRC           uint32  // of the content, if HasCRC
	HasCRC        bool

	// Sizes and CRCs describe the files the content holds. CRCs is nil where
	// one is not stored.
	Sizes []int64
	CRCs  []*uint32

	FirstPackStream int // index into the archive's packed streams
}
