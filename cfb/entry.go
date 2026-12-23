package cfb

import (
	"io"
	"io/fs"
	"iter"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// EntryType is the object type of a directory entry ([MS-CFB] 2.6.1).
type EntryType uint8

// The types an Entry can have.
const (
	TypeStorage EntryType = 1
	TypeStream  EntryType = 2
	TypeRoot    EntryType = 5 // the root storage
)

// String returns "storage", "stream" or "root".
func (t EntryType) String() string {
	switch t {
	case TypeStorage:
		return "storage"
	case TypeStream:
		return "stream"
	case TypeRoot:
		return "root"
	}
	return "unknown"
}

// Color is the colour of an entry's node in the red-black tree of its siblings
// ([MS-CFB] 2.6.4). The Reader does not check the balance it describes.
type Color uint8

// The node colours.
const (
	ColorRed   Color = 0
	ColorBlack Color = 1
)

// NoStream is the value of LeftID, RightID and ChildID when there is no entry.
const NoStream uint32 = 0xFFFFFFFF

// CLSID is an object class GUID as its 16 stored bytes.
type CLSID [16]byte

// String returns the GUID in the registry form
// "{00020D0B-0000-0000-C000-000000000046}": the first three groups are stored
// little-endian ([MS-DTYP] 2.3.4).
func (c CLSID) String() string {
	const hexDigits = "0123456789ABCDEF"
	b := []byte{'{'}
	for i, j := range [16]int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15} {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			b = append(b, '-')
		}
		b = append(b, hexDigits[c[j]>>4], hexDigits[c[j]&15])
	}
	return string(append(b, '}'))
}

// Entry is a storage or a stream of a compound file, or its root storage.
//
// Every storage is a root for what it holds: Child, Lookup, OpenStream,
// Children and All are relative to it. Entries belong to their Reader, which
// returns the same pointer for the same entry; do not modify them.
type Entry struct {
	// Name is the stored name, unchanged: it may hold control characters, as
	// in "\x05SummaryInformation", and in files that break the rules, '/'. A
	// unit of a surrogate pair without its partner becomes U+FFFD here; RawName
	// keeps it. The root's name is usually "Root Entry".
	Name string
	// RawName is the stored name in UTF-16 code units, without the
	// terminating null.
	RawName []uint16
	// Type says whether the entry is a storage, a stream or the root.
	Type EntryType
	// Size is the length of a stream in bytes; 0 for a storage and the root.
	Size int64
	// DeclaredSize is the length the directory states. It is Size, except for
	// a stream that recovery could only read in part.
	DeclaredSize int64
	// Damaged reports that recovery found something wrong with the entry: its
	// fields were repaired, no storage led to it, or its stream was cut short,
	// in which case Size is less than DeclaredSize.
	Damaged bool
	// CLSID is the object class of a storage.
	CLSID CLSID
	// StateBits are the user-defined flags of a storage.
	StateBits uint32
	// Created and Modified are CreatedFileTime and ModifiedFileTime in UTC.
	// They are the zero Time when not recorded (0) or past the year 9999.
	Created, Modified time.Time
	// CreatedFileTime and ModifiedFileTime are the stored values: counts of
	// 100 ns since 1601-01-01 UTC.
	CreatedFileTime, ModifiedFileTime uint64

	// The fields below are the rest of the directory entry, for tools that
	// inspect the format.

	// ID is the entry's index in the directory; the root's is 0.
	ID uint32
	// LeftID and RightID are the entry's siblings in the tree of its storage,
	// and ChildID is the top of the tree a storage holds; NoStream if none.
	LeftID, RightID, ChildID uint32
	// Color is the entry's colour in the sibling tree.
	Color Color
	// StartSector is the first sector of a stream's chain, a mini sector if
	// InMiniStream. For the root it is where the mini stream starts.
	StartSector uint32

	r        *Reader
	parent   *Entry
	children []*Entry // in the order of compareNames
	// raw and size are what the Reader itself relies on, out of the reach of
	// code that changes the exported fields.
	raw   []uint16
	size  int64
	typ   EntryType
	first uint32 // StartSector
	mini  bool   // the stream's content is in the mini stream
	err   error  // why an unreachable stream cannot be read
}

// IsDir reports whether the entry holds other entries: a storage or the root.
func (e *Entry) IsDir() bool { return e.typ != TypeStream }

// InMiniStream reports whether the entry is a stream stored in 64-byte mini
// sectors, as non-empty streams under 4096 bytes are.
func (e *Entry) InMiniStream() bool {
	return e.mini && e.size > 0
}

// Parent returns the storage that holds the entry, or nil for the root and for
// an entry from Reader.Unreachable.
func (e *Entry) Parent() *Entry { return e.parent }

// SafeName returns the name with everything escaped that would be unsafe in a
// file name, for listing and extraction. Each of U+0000-U+001F, U+007F-U+009F,
// the characters / \ : * ? " < > | % and each unpaired surrogate becomes '%'
// and four uppercase hex digits, as do a final '.' or space and every
// character of a name that is "." or "..". Different stored names give
// different safe names.
//
// Names that differ only in case cannot both be stored in one storage, and
// device names that some systems reserve are not rewritten.
func (e *Entry) SafeName() string { return safeName(e.raw) }

// Children iterates over the entries directly inside a storage, in the order of
// [MS-CFB] 2.6.4: shorter names first, then by uppercased code units. A stream
// has none.
func (e *Entry) Children() iter.Seq[*Entry] { return slices.Values(e.children) }

// All iterates over every entry inside a storage, depth first, each storage
// before what it holds and siblings in the order of Children. The path is the
// SafeName of each component from e, joined by '/'.
func (e *Entry) All() iter.Seq2[string, *Entry] {
	return func(yield func(string, *Entry) bool) {
		type level struct {
			prefix string
			rest   []*Entry
		}
		stack := []level{{rest: e.children}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if len(top.rest) == 0 {
				stack = stack[:len(stack)-1]
				continue
			}
			c := top.rest[0]
			top.rest = top.rest[1:]
			path := top.prefix + c.SafeName()
			if !yield(path, c) {
				return
			}
			if len(c.children) > 0 {
				stack = append(stack, level{prefix: path + "/", rest: c.children})
			}
		}
	}
}

// Child returns the entry with the given name directly inside e. Names match
// without regard to case, as [MS-CFB] 2.6.4 compares them. A name that is
// neither UTF-8 nor made by NameFromUTF16 matches nothing; ChildUTF16 looks up
// any stored name.
func (e *Entry) Child(name string) (*Entry, bool) {
	u, ok := nameUnits(name)
	if !ok {
		return nil, false
	}
	return e.ChildUTF16(u)
}

// ChildUTF16 is Child for a name given as UTF-16 code units.
func (e *Entry) ChildUTF16(name []uint16) (*Entry, bool) {
	i, ok := slices.BinarySearchFunc(e.children, name, func(c *Entry, n []uint16) int {
		return compareNames(c.raw, n)
	})
	if !ok {
		return nil, false
	}
	return e.children[i], true
}

// Lookup returns the entry at a path below e: stored names separated by '/',
// each matched as by Child. Empty components are ignored, so "" is e itself. If
// there is no such entry the error matches fs.ErrNotExist. A name that itself
// holds '/' can only be reached with Child.
func (e *Entry) Lookup(path string) (*Entry, error) {
	at := e
	for name := range strings.SplitSeq(path, "/") {
		if name == "" {
			continue
		}
		next, ok := at.Child(name)
		if !ok {
			return nil, &fs.PathError{Op: "lookup", Path: path, Err: fs.ErrNotExist}
		}
		at = next
	}
	return at, nil
}

// Open returns a reader of a stream's content, positioned at its start. Each
// call returns an independent reader, which also seeks and implements
// io.ReaderAt; content is read from the input as it is asked for. A storage has
// no content of its own and opens as an empty stream.
//
// Errors of the input are returned by the reader as they are, except an early
// end, which is a FormatError. Open itself fails only for a stream from
// Reader.Unreachable that cannot be read.
func (e *Entry) Open() (*io.SectionReader, error) {
	if e.err != nil {
		return nil, e.err
	}
	return io.NewSectionReader(e.data(), 0, e.size), nil
}

// OpenStream is Lookup followed by Open.
func (e *Entry) OpenStream(path string) (*io.SectionReader, error) {
	t, err := e.Lookup(path)
	if err != nil {
		return nil, err
	}
	return t.Open()
}

// Append appends a stream's whole content to dst and returns the extended
// slice. On error it returns dst as it was passed. A storage appends nothing.
func (e *Entry) Append(dst []byte) ([]byte, error) {
	if e.err != nil {
		return dst, e.err
	}
	if uint64(e.size) > uint64(maxInt-len(dst)) {
		return dst, &LimitError{Format: format, Entry: e.Name, Limit: "MaxEntrySize", Max: int64(maxInt - len(dst)), Value: e.size}
	}
	n := int(e.size)
	out := slices.Grow(dst, n)[:len(dst)+n]
	if _, err := e.data().ReadAt(out[len(dst):], 0); err != nil && err != io.EOF {
		return dst, err
	}
	return out, nil
}

const maxInt = int(^uint(0) >> 1)

// compareNames orders sibling names as [MS-CFB] 2.6.4 does.
func compareNames(a, b []uint16) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	for i, x := range a {
		if y := b[i]; x != y {
			if d := int(upper(x)) - int(upper(y)); d != 0 {
				return d
			}
		}
	}
	return 0
}

// upper is the simple uppercase mapping of one code unit. Surrogates have none
// ([MS-CFB] 2.6.4).
func upper(u uint16) uint16 {
	return uint16(unicode.ToUpper(rune(u)))
}

// escapeAt reports whether the code unit at name[i] is escaped in a safe name,
// and the number of units it takes: 2 for a surrogate pair.
func escapeAt(name []uint16, i int) (escape bool, units int) {
	u := name[i]
	switch {
	case u < 0x20 || u >= 0x7F && u <= 0x9F:
		return true, 1
	case u >= 0xD800 && u <= 0xDBFF:
		if i+1 < len(name) && name[i+1] >= 0xDC00 && name[i+1] <= 0xDFFF {
			return false, 2
		}
		return true, 1
	case u >= 0xDC00 && u <= 0xDFFF:
		return true, 1
	}
	switch u {
	case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '%':
		return true, 1
	case '.', ' ':
		if i == len(name)-1 {
			return true, 1
		}
		// The first dot of "..", the only dot name the rule above misses.
		return u == '.' && len(name) == 2 && name[1] == '.', 1
	}
	return false, 1
}

func safeName(name []uint16) string {
	const hexDigits = "0123456789ABCDEF"
	b := make([]byte, 0, len(name))
	for i := 0; i < len(name); {
		escape, units := escapeAt(name, i)
		u := name[i]
		switch {
		case escape:
			b = append(b, '%', hexDigits[u>>12], hexDigits[u>>8&15], hexDigits[u>>4&15], hexDigits[u&15])
		case units == 2:
			b = utf8.AppendRune(b, utf16.DecodeRune(rune(u), rune(name[i+1])))
		default:
			b = utf8.AppendRune(b, rune(u))
		}
		i += units
	}
	return string(b)
}

// safeNameLen is len(safeName(name)) without building it.
func safeNameLen(name []uint16) int {
	n := 0
	for i := 0; i < len(name); {
		escape, units := escapeAt(name, i)
		switch {
		case escape:
			n += 5
		case units == 2:
			n += 4
		default:
			n += utf8.RuneLen(rune(name[i]))
		}
		i += units
	}
	return n
}

// String returns the name of the value: "red" or "black",
// or "unknown" for a value that is none of the constants.
func (c Color) String() string {
	names := [...]string{"red", "black"}
	if int(c) < len(names) {
		return names[c]
	}
	return "unknown"
}
