package gzip

import (
	"time"

	"recursiveai.org/go/onearchive/internal/deflate"
)

// Operating system values of Header.OS (RFC 1952 2.3.1).
const (
	OSFAT     byte = 0
	OSUnix    byte = 3
	OSNTFS    byte = 11
	OSUnknown byte = 255
)

// Header is the header of a member.
type Header struct {
	// Name and Comment are the FNAME and FCOMMENT fields, which the format
	// stores as ISO 8859-1; empty if absent.
	Name    string
	Comment string
	// Extra is the FEXTRA field, nil if absent.
	Extra []byte
	// ModTime is MTIME, to the second, in UTC; zero if not set. A Writer writes
	// "not set" for a time the field cannot hold, before 1970 or after
	// February 2106.
	ModTime time.Time
	// OS is the operating system or file system the file came from.
	OS byte
	// ExtraFlags is XFL: 2 for slowest compression, 4 for fastest. A Writer
	// ignores it and writes what its level calls for.
	ExtraFlags byte
	// Text is FTEXT, a hint that the content is text.
	Text bool
	// HeaderCRC is FHCRC: the header carries its own CRC.
	HeaderCRC bool
	// Flags is the FLG byte as read. It tells a present but empty Name or
	// Comment from an absent one.
	Flags byte
}

// Header returns the header of the member being read, reading it first if no
// Read has done so. After the last member it returns that member's header.
func (z *Reader) Header() (Header, error) {
	g, err := z.r.Header()
	if err != nil {
		return Header{}, err
	}
	h := Header{
		Name: latin1(g.Name), Comment: latin1(g.Comment), Extra: g.Extra,
		OS: g.OS, ExtraFlags: g.XFL, Flags: g.Flags,
		Text: g.Flags&deflate.FlagText != 0, HeaderCRC: g.Flags&deflate.FlagHCRC != 0,
	}
	if g.ModTime != 0 {
		h.ModTime = time.Unix(int64(g.ModTime), 0).UTC()
	}
	return h, nil
}

func latin1(b []byte) string {
	for _, c := range b {
		if c >= 0x80 {
			r := make([]rune, len(b))
			for i, c := range b {
				r[i] = rune(c)
			}
			return string(r)
		}
	}
	return string(b)
}
