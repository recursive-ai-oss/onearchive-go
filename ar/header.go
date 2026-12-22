package ar

import (
	"io/fs"
	"time"
)

// Format is one of the conventions for names.
type Format uint8

// The conventions. A Writer takes FormatUnknown as FormatGNU.
const (
	FormatUnknown Format = iota
	FormatGNU            // "name/", longer names in a "//" table
	FormatBSD            // bare names, longer ones in front of the content
	FormatCommon         // "name/" only: names of up to 15 bytes
)

// String returns "gnu", "bsd", "common" or "unknown".
func (f Format) String() string {
	switch f {
	case FormatGNU:
		return "gnu"
	case FormatBSD:
		return "bsd"
	case FormatCommon:
		return "common"
	}
	return "unknown"
}

// NameStyle is how a member's name is stored.
type NameStyle uint8

// The styles of names.
const (
	NameInline   NameStyle = iota // in the header's name field
	NameGNUTable                  // "/offset" into the "//" table
	NameBSD                       // "#1/length", the name in front of the content
)

// String returns "inline", "gnu-table" or "bsd".
func (s NameStyle) String() string {
	switch s {
	case NameGNUTable:
		return "gnu-table"
	case NameBSD:
		return "bsd"
	}
	return "inline"
}

// MemberKind tells a file from the tables an archive keeps about itself.
type MemberKind uint8

// The kinds of members.
const (
	MemberRegular       MemberKind = iota
	MemberSymbolTable              // "/", "/SYM64/" or "__.SYMDEF..."; not interpreted
	MemberLongNameTable            // "//"
)

// String returns "regular", "symbol-table" or "long-name-table".
func (k MemberKind) String() string {
	switch k {
	case MemberSymbolTable:
		return "symbol-table"
	case MemberLongNameTable:
		return "long-name-table"
	}
	return "regular"
}

// NoPermissions as UnixMode writes a mode without permission bits, which zero,
// the default mode, does not. A Reader reports a stored mode without
// permission bits as NoPermissions.
const NoPermissions = 1 << 32

// Header describes one member.
type Header struct {
	// Name is the decoded name: UTF-8 when the stored bytes are valid UTF-8,
	// else Latin-1. It is not sanitised, and '/' has no meaning to ar.
	Name string
	// RawName is the name's stored bytes. A Writer stores them when Name is
	// what they decode to, so that a member read and written again keeps its
	// name byte for byte; otherwise it stores the bytes of Name.
	RawName []byte

	// Type is the type of what is being stored, as the type bits of an
	// fs.FileMode. An archive holds regular files only, which is zero; a Writer
	// refuses anything else, and a Reader never sets it.
	Type fs.FileMode
	// Size is the length of the content.
	Size int64

	// UnixMode holds the permission, set-id and sticky bits. A Writer keeps the
	// low 12 bits and writes zero as 0644; NoPermissions writes none.
	UnixMode int64
	UID, GID int64

	// Modified is the modification time, stored in whole seconds since 1970. A
	// zero Modified is written as 1970-01-01; an earlier time is refused.
	Modified time.Time
}

// FileMode returns the type and permissions as an fs.FileMode.
func (h *Header) FileMode() fs.FileMode {
	m := h.Type.Type() | fs.FileMode(h.UnixMode&0o777)
	if h.UnixMode&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if h.UnixMode&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if h.UnixMode&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

const (
	magic     = "!<arch>\n"
	thinMagic = "!<thin>\n"
	// A header: name (16), time (12), user (6), group (6), mode (8), size
	// (10) and the two bytes "`\n" (ar(5)).
	headerLen = 60
	nameLen   = 16
	bsdPrefix = "#1/"
	// The largest values of the decimal fields.
	maxID   = 999_999
	maxTime = 999_999_999_999
	maxSize = 9_999_999_999
)

// symbolTableNames are the names of the symbol tables of BSD archives.
func isSymbolTableName(name []byte) bool {
	switch string(name) {
	case "__.SYMDEF", "__.SYMDEF SORTED", "__.SYMDEF_64", "__.SYMDEF_64 SORTED":
		return true
	}
	return false
}
