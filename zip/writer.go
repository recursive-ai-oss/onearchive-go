package zip

import (
	"context"
	"io"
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
}

// WithLevel sets the compression level of every entry the Writer compresses,
// all its Deflate entries included, on the scale of each entry's method. There
// is no level per entry. The default is each method's own default level. A level the method does not
// have is reported when the entry is created.
func WithLevel(level int) WriterOption {
	return func(c *writerConfig) { c.level, c.levelSet = level, true }
}

// WithZip64 sets when ZIP64 is used. The default is Zip64Auto.
func WithZip64(mode Zip64Mode) WriterOption {
	return func(c *writerConfig) { c.zip64 = mode }
}

// WithDataDescriptors sets when Create uses data descriptors. The default is
// DescriptorAuto. Add and CreateRaw are not affected.
func WithDataDescriptors(mode DescriptorMode) WriterOption {
	return func(c *writerConfig) { c.descriptors = mode }
}

// WithEncryption encrypts the entries written by Create and Add with WinZip AES
// (AES128, AES192 or AES256) under password. Other values of e, except
// NoEncryption, are reported when an entry is created.
func WithEncryption(e Encryption, password string) WriterOption {
	return func(c *writerConfig) { c.encryption, c.password = e, password }
}

// WithRandom sets the source of encryption salts. The default is crypto/rand.
// Encrypted output repeats only if the source does; a predictable source
// weakens the encryption.
func WithRandom(r io.Reader) WriterOption {
	return func(c *writerConfig) { c.random = r }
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

// Create starts an entry whose content is then written to the result. h.Method
// chooses the compression. CRC32 and CompressedSize are computed. An h.Size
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
func (w *Writer) Create(h *Header) (io.WriteCloser, error) {
	return w.create(h)
}

// Add writes a whole entry. It computes CRC32 and both sizes and never uses a
// data descriptor. Empty data is stored, whatever the method. Its headers are
// made as Create makes them, the DOS date and time included.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A cancelled
// Writer cannot be used further.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) error {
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
func (w *Writer) CreateRaw(h *Header) (io.WriteCloser, error) {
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
func (w *Writer) Copy(e *Entry) error {
	return w.CopyContext(context.Background(), e)
}

// CopyContext is Copy, stopping with ctx's error when ctx is done. A cancelled
// Writer cannot be used further.
func (w *Writer) CopyContext(ctx context.Context, e *Entry) error {
	return w.copy(ctx, e)
}

// SetComment sets the archive comment, at most 65535 bytes, written as they are:
// pass UTF-8 text, or string(r.RawComment()) to keep the stored bytes of another
// archive. It must be called before Close.
func (w *Writer) SetComment(comment string) error {
	return w.setComment(comment)
}

// Close writes the central directory and end records. It does not close the
// underlying writer.
func (w *Writer) Close() error {
	return w.close()
}
