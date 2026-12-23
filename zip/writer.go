package zip

import (
	"context"
	"fmt"
	"io"
	"io/fs"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/ppmd"
)

// Zip64Mode says when a Writer uses ZIP64 records.
type Zip64Mode uint8

// The ZIP64 modes.
const (
	Zip64Auto   Zip64Mode = iota // only where a size, offset or count needs it
	Zip64Always                  // for every entry and the end records
	Zip64Never                   // fail instead
)

// DescriptorMode says when Create puts a data descriptor after an entry.
type DescriptorMode uint8

// The data descriptor modes.
const (
	// DescriptorAuto patches the local header if the output is an
	// io.WriteSeeker that can seek and writes a descriptor if not. A file
	// opened with O_APPEND cannot be patched: choose DescriptorAlways.
	DescriptorAuto DescriptorMode = iota
	// DescriptorAlways gives the same bytes on every kind of output.
	DescriptorAlways
	// DescriptorNever makes Create fail on output that cannot seek.
	DescriptorNever
)

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	level       int
	levelSet    bool
	zip64       Zip64Mode
	descriptors DescriptorMode
	encryption  Encryption
	password    string
	random      io.Reader
	aeVersion   int
	ppmd        *ppmd.Params
}

// WithLevel sets the compression level of every entry the Writer compresses,
// on the scale of each entry's method: 0 to 9 for Deflate and Deflate64, 1 to 9
// for BZip2 and PPMd, 0 to 9 for LZMA and XZ, and zstd's levels for Zstd. There is no
// level per entry. The default is each method's own default level. A level that
// no method has is an error matching fs.ErrInvalid from every method that
// writes, Close included. One that only the entry's method lacks is reported
// when the entry is created.
func WithLevel(level int) WriterOption {
	return func(c *writerConfig) { c.level, c.levelSet = level, true }
}

// WithZip64 sets when ZIP64 is used. The default is Zip64Auto. A value that is
// none of the modes is an error matching fs.ErrInvalid from the first Create or
// Add, as from every method that writes, Close included.
func WithZip64(mode Zip64Mode) WriterOption {
	return func(c *writerConfig) { c.zip64 = mode }
}

// WithDataDescriptors sets when Create uses data descriptors. The default is
// DescriptorAuto. Add and CreateRaw are not affected. A value that is none of
// the modes is refused as WithZip64 refuses one.
func WithDataDescriptors(mode DescriptorMode) WriterOption {
	return func(c *writerConfig) { c.descriptors = mode }
}

// WithEncryption encrypts every file and symbolic link written by Create and
// Add, empty ones included, with WinZip AES (AES128, AES192 or AES256) under
// password, which is used as its bytes (UTF-8). Directories are not encrypted,
// and names, sizes and times never are. NoEncryption, the default, encrypts
// nothing.
//
// CreateRaw and Copy write stored bytes as they are and cannot encrypt them, so
// with this option they refuse, with an error matching fs.ErrInvalid, a file
// whose header is not marked FlagEncrypted. Directories without content are
// accepted.
//
// A wrong setting is returned by every method that writes, Close included,
// whatever the entries are: an empty password (an error matching ErrPassword),
// ZipCrypto, which is broken and only read, or another value of e
// (ErrUnsupported), and a password with NoEncryption, which would be dropped
// (fs.ErrInvalid).
//
// Each entry gets a random salt, so encrypted output differs from run to run.
// It is the one exception to the Writer's output depending only on its input
// and options; see WithRandom.
func WithEncryption(e Encryption, password string) WriterOption {
	return func(c *writerConfig) { c.encryption, c.password = e, password }
}

// WithAEVersion sets the version of WinZip AES that WithEncryption writes: 2
// (AE-2, the default), which stores no CRC-32, so that nothing about the
// content shows, or 1 (AE-1), which stores it. Zero means 2. Another value is an
// error matching fs.ErrInvalid from every method that writes, with or without
// WithEncryption.
func WithAEVersion(version int) WriterOption {
	return func(c *writerConfig) { c.aeVersion = version }
}

// WithRandom sets the source of encryption salts, which is read for 8, 12 or
// 16 bytes for each encrypted entry, as the key length asks. The default, also
// for nil, is crypto/rand. It is meant for reproducible tests: a source that
// can be predicted or that repeats weakens the encryption badly.
func WithRandom(r io.Reader) WriterOption {
	return func(c *writerConfig) { c.random = r }
}

// WithPPMd sets the parameters of PPMd entries in place of those of the level.
// Zip files hold variant I: p.Variant is ppmd.VariantI or left zero. p.Order is 2 to 16,
// p.Memory a whole number of MiB from 1 to 256, and p.Restore
// ppmd.Restart or ppmd.CutOff; zero Order and Memory mean that package's
// defaults. Another variant, or parameters a zip cannot hold, are an error
// matching fs.ErrInvalid from every method that writes, whether or not an entry
// uses PPMd.
//
// Without it the level, 1 to 9 (default 5), chooses them as 7-Zip does, with no
// more memory than the content, where its length is declared, can use.
func WithPPMd(p ppmd.Params) WriterOption {
	return func(c *writerConfig) { c.ppmd = &p }
}

// check refuses settings that could only be ignored or changed. It is made
// before anything is written, whether or not an entry would use them.
func (c *writerConfig) check() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("zip: "+format+": %w", append(args, fs.ErrInvalid)...)
	}
	switch {
	case c.zip64 > Zip64Never:
		return bad("there is no Zip64Mode %d", c.zip64)
	case c.descriptors > DescriptorNever:
		return bad("there is no DescriptorMode %d", c.descriptors)
	case c.aeVersion < 0 || c.aeVersion > 2:
		return bad("there is no AE-%d", c.aeVersion)
	case c.encryption == NoEncryption && c.password != "":
		return bad("a password with NoEncryption")
	case c.encryption != NoEncryption && (c.encryption < AES128 || c.encryption > AES256):
		return core.Invalid(&UnsupportedError{Format: format, Feature: "writing encryption other than WinZip AES"})
	case c.encryption != NoEncryption && c.password == "":
		return core.Invalid(&PasswordError{Format: format})
	}
	if c.levelSet {
		lowest, highest := 0, 0
		for _, m := range codecs {
			lowest, highest = min(lowest, m.minLevel), max(highest, m.maxLevel)
		}
		if c.level < lowest || c.level > highest {
			return bad("no method has compression level %d", c.level)
		}
	}
	if c.ppmd != nil {
		q := *c.ppmd
		if q.Variant != 0 && q.Variant != ppmd.VariantI {
			return bad("PPMd entries are variant I, not %v", q.Variant)
		}
		q.Variant = ppmd.VariantI
		if _, err := q.AppendZipHeader(nil); err != nil {
			return fmt.Errorf("zip: %w: %w", fs.ErrInvalid, err)
		}
	}
	return nil
}

// aes returns the AES field of the entries the options ask to be encrypted,
// less the compression method. The settings have passed check.
func (c *writerConfig) aes() aesField {
	version := c.aeVersion
	if version == 0 {
		version = 2
	}
	return aesField{version: uint8(version), strength: uint8(c.encryption-AES128) + 1}
}

// Writer writes an archive, in the order of the calls, to output that need not
// seek. It is not safe for concurrent use. The same calls and options give the
// same bytes, unless entries are encrypted with random salts.
//
// One entry is written at a time: starting another, or closing the Writer,
// closes the one still open and reports its error. A Header passed to a method
// is neither changed nor retained.
type Writer struct {
	state writerState
}

// NewWriter returns a Writer on w. Close must be called to write the central
// directory.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	z := &Writer{state: writerState{w: w}}
	for _, o := range opts {
		o(&z.state.cfg)
	}
	return z
}

// Create starts an entry whose content is then written to the result.
//
// h.Method chooses the compression, and its zero value is Store, which does not
// compress: set Method to Deflate for an ordinary compressed entry.
//
// CRC32 and CompressedSize are computed. An h.Size
// above zero declares the content length, which Close then requires; an entry of
// undeclared length that reaches 4 GiB needs WithZip64(Zip64Always). Unless the
// output can seek, a data descriptor follows the data. Directories take no
// content, and an entry to which nothing is written is stored, with no data.
//
// Create and Add encode Name and Comment, choose the flags, derive the DOS date
// and time from Modified or, when it is zero, take DOSDate and DOSTime as they
// are (both zero give 1980-01-01), and write their own ZIP64, extended timestamp and NTFS fields
// in place of any in Extra. A zero CreatorVersion with zero ExternalAttrs gives
// mode 0644, or 0755 for a directory. Devices, FIFOs and sockets are
// unsupported.
func (w *Writer) Create(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	return w.create(h)
}

// Add writes a whole entry. It computes CRC32 and both sizes and never uses a
// data descriptor.
//
// h.Method chooses the compression, and its zero value is Store, which does not
// compress: set Method to Deflate for an ordinary compressed entry.
//
// Empty data is stored, whatever the method. The headers are made as Create
// makes them, the DOS date and time included.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A cancelled
// Writer cannot be used further.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) (err error) {
	defer w.mark(&err)
	return w.add(ctx, h, data)
}

// CreateRaw starts an entry whose stored bytes, already compressed (and
// encrypted if so flagged), are written to the result. Method, Flags, CRC32,
// CompressedSize and Size are taken from h as given and are not checked against
// the data; exactly CompressedSize bytes must be written. A data descriptor
// follows only if Flags has FlagDataDescriptor. Extra is written as given
// except its ZIP64 field, which follows the sizes. RawName and RawComment are
// written as they are; a nil one is encoded from Name or Comment. The DOS date
// and time are written as given, or derived from Modified if both are zero.
// ReaderVersion is raised to what the method and layout need, and a zero
// CreatorVersion chooses Unix, with mode 0644 if ExternalAttrs is zero too.
//
// With WithEncryption the bytes are still written as they are, so a file whose
// Flags lack FlagEncrypted is refused with an error matching fs.ErrInvalid.
func (w *Writer) CreateRaw(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	return w.createRaw(h)
}

// Copy writes e, from any Reader, with its compressed bytes unchanged and its
// headers normalised. Nothing is decompressed and no password is needed. Name,
// comment, extra field, times, attributes, Method, CRC-32 and sizes are those
// of e. The local header carries the CRC-32 and sizes, FlagDataDescriptor is
// cleared and no descriptor follows the data, even when the source used one.
// ZIP64 fields are regenerated as needed. ReaderVersion is kept, but raised to
// what the method and ZIP64 need when it is lower, zero included.
//
// The one exception is a ZipCrypto entry that has a data descriptor: it keeps
// both, because its password check byte depends on the flag (APPNOTE 6.1.6) and
// could not be rewritten without the password.
//
// With WithEncryption an encrypted entry keeps its own encryption and password,
// and an unencrypted file is refused with an error matching fs.ErrInvalid: its
// bytes cannot be both unchanged and encrypted. The Writer stays usable.
func (w *Writer) Copy(e *Entry) error {
	return w.CopyContext(context.Background(), e)
}

// CopyContext is Copy, stopping with ctx's error when ctx is done. A cancelled
// Writer cannot be used further.
func (w *Writer) CopyContext(ctx context.Context, e *Entry) (err error) {
	defer w.mark(&err)
	return w.copy(ctx, e)
}

// SetComment sets the archive comment, at most 65535 bytes, written as they are:
// pass UTF-8 text, or string(r.RawComment()) to keep the stored bytes of another
// archive. It must be called before Close.
func (w *Writer) SetComment(comment string) (err error) {
	defer w.mark(&err)
	return w.setComment(comment)
}

// Close writes the central directory and end records. It does not close the
// underlying writer.
func (w *Writer) Close() error {
	return w.close()
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (w *Writer) mark(err *error) {
	if w.state.err == nil && !w.state.closed {
		*err = core.Refused(*err)
	}
}

// String returns the name of the value: "auto", "always" or "never",
// or "unknown" for a value that is none of the constants.
func (m Zip64Mode) String() string {
	names := [...]string{"auto", "always", "never"}
	if int(m) < len(names) {
		return names[m]
	}
	return "unknown"
}

// String returns the name of the value: "auto", "always" or "never",
// or "unknown" for a value that is none of the constants.
func (m DescriptorMode) String() string {
	names := [...]string{"auto", "always", "never"}
	if int(m) < len(names) {
		return names[m]
	}
	return "unknown"
}
