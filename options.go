package onearchive

import (
	"fmt"
	"io/fs"
)

// Option configures how an archive is opened and read. Every Option is also an
// ExtractOption.
type Option interface {
	ExtractOption
	reading()
}

// ExtractOption configures an extraction.
type ExtractOption interface {
	apply(*config)
}

type config struct {
	limits     Limits
	recovery   bool
	fileName   string
	format     Format // forced; FormatUnknown to detect
	comp       Compression
	compSet    bool
	tar        tarReaderOptions
	zip        zipReaderOptions
	cpio       cpioReaderOptions
	ar         arReaderOptions
	iso        isoReaderOptions
	cab        cabReaderOptions
	rar        rarReaderOptions
	sevenZip   sevenZipReaderOptions
	password   string
	compressed bool // the container is inside a compressed stream

	sanitize     bool
	symlinks     LinkPolicy
	skipHard     bool
	skipSpecial  bool
	existing     ExistingPolicy
	writeThrough bool
	specialBits  bool
	noPerm       bool
	noTimes      bool
	filter       func(*Entry) bool
	damaged      DamagedPolicy
}

func newConfig(opts []Option) config {
	var c config
	for _, o := range opts {
		o.apply(&c)
	}
	return c
}

type readOption func(*config)

func (f readOption) apply(c *config) { f(c) }
func (f readOption) reading()        {}

type extractOption func(*config)

func (f extractOption) apply(c *config) { f(c) }

// WithLimits sets the limits. The default is the zero Limits. Entry count, names
// and declared sizes are checked as entries are read, filtered ones included;
// the expansion ratio applies to compressed archives and to zip entries.
//
// Given to Archive.Extract rather than at opening, it replaces the limits for
// that extraction, except for a stream that is already being read.
func WithLimits(l Limits) Option {
	return readOption(func(c *config) { c.limits = l })
}

// WithFileName gives the archive's file name, used to recognise content that
// does not tell its format, such as an empty tar, and to name the entry of a
// single compressed file. Open sets it from the path. It takes effect at
// opening.
func WithFileName(name string) Option {
	return readOption(func(c *config) { c.fileName = name })
}

// WithRecovery reads what it can of a damaged archive, as the WithRecovery of
// the format's own package does, for compound files and zips; other formats
// are not affected. It takes effect at opening, and is off by default.
//
// Entry.Damaged is set for the files of a compound file that can only be read
// in part, and for the zip entries found damaged on opening. A zip entry whose
// data does not decode, or fails its CRC-32, still gives that error when read,
// so DamagedSkip is what gets an extraction past the damaged ones. In a zip
// read from a stream, damage is met only as it is reached: Entry.Damaged is not
// set, and reading a damaged entry gives its error.
func WithRecovery() Option {
	return readOption(func(c *config) { c.recovery = true })
}

// DamagedPolicy says what extraction does with a file that recovery found
// damaged: its content may be shorter than it was.
type DamagedPolicy uint8

// The policies.
const (
	// DamagedKeep writes what could be read.
	DamagedKeep DamagedPolicy = iota
	// DamagedSkip writes nothing for the file.
	DamagedSkip
	// DamagedFail ends the extraction with a FormatError naming the entry.
	DamagedFail
)

// WithDamagedEntries sets what is done with damaged files, which appear only
// with WithRecovery. The default is DamagedKeep. ExtractResult reports them in
// every case.
// A value that is none of the policies makes extraction fail with an error
// matching fs.ErrInvalid, before anything is written.
func WithDamagedEntries(p DamagedPolicy) ExtractOption {
	return extractOption(func(c *config) { c.damaged = p })
}

// LinkPolicy says what extraction does with symbolic links.
type LinkPolicy uint8

// The link policies.
const (
	// LinkSafe creates a link only if its target is relative, has no ".."
	// after a name and stays inside the target directory; else the rule
	// "link-escape" refuses it.
	LinkSafe LinkPolicy = iota
	// LinkSkip creates no links.
	LinkSkip
	// LinkUnsafe creates links with whatever target is stored. Nothing is
	// written through them unless WithWriteThroughSymlinks is also given.
	LinkUnsafe
)

// ExistingPolicy says what extraction does when an entry's destination exists,
// whether it was there before or an earlier entry made it.
type ExistingPolicy uint8

// The policies.
const (
	// ExistingRefuse refuses the entry with the rule "existing-file".
	ExistingRefuse ExistingPolicy = iota
	// ExistingSkip leaves what is there.
	ExistingSkip
	// ExistingOverwrite replaces files, links and empty directories. A link is
	// removed, never written through; a directory with content is never
	// removed.
	ExistingOverwrite
)

// checkPolicies refuses a value that is none of its policy's: a wrong setting
// is never read as another one.
func (c *config) checkPolicies() error {
	var what string
	var v uint8
	switch {
	case c.symlinks > LinkUnsafe:
		what, v = "LinkPolicy", uint8(c.symlinks)
	case c.existing > ExistingOverwrite:
		what, v = "ExistingPolicy", uint8(c.existing)
	case c.damaged > DamagedFail:
		what, v = "DamagedPolicy", uint8(c.damaged)
	default:
		return nil
	}
	return fmt.Errorf("onearchive: %d is not a %s: %w", v, what, fs.ErrInvalid)
}

// WithSanitizedPaths makes extraction drop the root, drive and "." and ".."
// components of unsafe names instead of refusing them. Link targets are not
// changed.
func WithSanitizedPaths() ExtractOption {
	return extractOption(func(c *config) { c.sanitize = true })
}

// WithSymlinks sets what is done with symbolic links. The default is LinkSafe.
// A value that is none of the policies makes extraction fail with an error
// matching fs.ErrInvalid, before anything is written.
func WithSymlinks(p LinkPolicy) ExtractOption {
	return extractOption(func(c *config) { c.symlinks = p })
}

// WithSkipHardLinks skips hard links. By default one is made if its target is a
// file that this extraction wrote, and refused with the rule "hardlink-target"
// otherwise.
func WithSkipHardLinks() ExtractOption {
	return extractOption(func(c *config) { c.skipHard = true })
}

// WithSkipSpecialFiles skips devices, FIFOs and sockets, which are never
// created. By default they are refused with the rule "special-file".
func WithSkipSpecialFiles() ExtractOption {
	return extractOption(func(c *config) { c.skipSpecial = true })
}

// WithExisting sets what is done when a destination exists. The default is
// ExistingRefuse.
// A value that is none of the policies makes extraction fail with an error
// matching fs.ErrInvalid, before anything is written.
func WithExisting(p ExistingPolicy) ExtractOption {
	return extractOption(func(c *config) { c.existing = p })
}

// WithWriteThroughSymlinks lets entries be written through symbolic links that
// are among their parent directories, from the archive or already on disk. By
// default the rule "link-write-through" refuses them. A link leading outside the
// target directory is still refused, unless the links are also unrestricted
// with WithSymlinks(LinkUnsafe): the two together let an archive write anywhere
// the process can.
func WithWriteThroughSymlinks() ExtractOption {
	return extractOption(func(c *config) { c.writeThrough = true })
}

// WithSpecialModeBits keeps the setuid, setgid and sticky bits, which are
// dropped by default.
func WithSpecialModeBits() ExtractOption {
	return extractOption(func(c *config) { c.specialBits = true })
}

// WithoutPermissions leaves files and directories with the permissions the
// system gives new ones. By default stored permissions are applied, except on
// Windows.
func WithoutPermissions() ExtractOption {
	return extractOption(func(c *config) { c.noPerm = true })
}

// WithoutTimes leaves modification times as the writing sets them. By default
// stored times are applied to files and directories.
func WithoutTimes() ExtractOption {
	return extractOption(func(c *config) { c.noTimes = true })
}

// WithFilter extracts only the entries for which keep returns true. An excluded
// entry is counted as skipped and not judged; excluding a directory does not
// exclude what is in it.
func WithFilter(keep func(*Entry) bool) ExtractOption {
	return extractOption(func(c *config) { c.filter = keep })
}

// FormatOption says what an archive is: an Option for reading one and a
// CreateOption for making one.
type FormatOption interface {
	Option
	CreateOption
}

type formatOption Format

func (f formatOption) apply(c *config)             { c.format = Format(f) }
func (f formatOption) applyCreate(c *createConfig) { c.format = Format(f) }
func (formatOption) reading()                      {}

// WithFormat states the format instead of having it detected, or chosen from
// the name of a file to be made. Reading, FormatSingle gives the content of a
// compressed file as it is, whatever it holds; FormatUnknown detects. It takes
// effect at opening.
func WithFormat(f Format) FormatOption { return formatOption(f) }

type compressionOption Compression

func (o compressionOption) apply(c *config) { c.comp, c.compSet = Compression(o), true }
func (o compressionOption) applyCreate(c *createConfig) {
	c.comp, c.compSet = Compression(o), true
}
func (compressionOption) reading() {}

// WithCompression states the compression around the archive instead of having
// it detected, or chosen from the name of a file to be made. NoCompression
// states that there is none. It takes effect at opening.
func WithCompression(c Compression) FormatOption { return compressionOption(c) }
