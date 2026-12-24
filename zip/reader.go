package zip

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"iter"
	"os"
	"slices"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits           Limits
	lazy             bool
	recovery         bool
	skipChecksum     bool
	maxDirectorySize int64
	maxRecoveryBytes int64
	password         string
	decodeName       func([]byte) string
}

// WithLimits sets the limits. The default is the zero Limits. Entry count, name
// length and depth and declared sizes are checked before anything is allocated
// for them.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithLazyDirectory makes the Reader read the central directory record by
// record instead of holding it, so that memory does not grow with the number of
// entries. The same checks are made and the same entries returned; each call to
// Entries reads the directory again and returns new Entry values.
func WithLazyDirectory() ReaderOption {
	return func(c *readerConfig) { c.lazy = true }
}

// WithRecovery makes a Reader or a StreamReader get what it can from a damaged
// archive. Recovery is off by default and limits still apply. NewStreamReader
// says what it does reading forward; the rest of this is about a Reader.
//
// The central directory is used when it can be, and every entry it lists then has a
// local header where it says. Otherwise the entries are found from the local
// headers, scanning forward past damage; they have no comment, attributes or
// version made by, and WithLazyDirectory has no effect. Such a Reader opens if
// it finds any entry. What was wrong is listed by Reader.Damage.
//
// Damage that leaves an entry's data whole is made up for where the data shows
// what was meant. A version needed that no archive has is passed over. A wrong
// extra field length is replaced by one that leads to data which ends where it
// should and has the right CRC-32. A data descriptor that is cut off, has lost
// or gained bytes, or has a wrong size, is done without if the compressed data
// says where it ends; where the CRC-32 is lost with it, the content is not
// checked and Damage says so. A damaged CRC-32 cannot be told from damaged
// data and stays an error. Stored data has no end of its own, and is done
// without a descriptor only if what is left of one holds its CRC-32 or its
// sizes. A header whose name or extra field takes in the next one does not
// hide it.
//
// The size limits apply to what the entries hold. A size that a header declares
// and nothing confirms is not held against the other entries, and a directory
// that declares more than the limits allow is given up for the local headers.
//
// Reading forward, a StreamReader does less: it cannot go back far, and does
// not mend an extra field length, as it cannot look at an entry's data before
// handing out its header.
func WithRecovery() ReaderOption {
	return func(c *readerConfig) { c.recovery = true }
}

// WithMaxDirectorySize bounds the central directory a Reader holds in memory.
// Zero means the default of 128 MiB, a negative value no limit. It does not
// apply with WithLazyDirectory.
func WithMaxDirectorySize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxDirectorySize = n }
}

// WithMaxRecoveryBytes bounds the bytes recovery passes over or examines again,
// in a Reader or a StreamReader; going past it is an error matching ErrLimit.
// What it reads to prove that an entry is whole counts too, so a small limit
// finds little.
// What was found up to then is not lost: see NewReader and StreamReader.Next.
// Zero means the default of 1 GiB, a negative value no limit.
func WithMaxRecoveryBytes(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxRecoveryBytes = n }
}

// WithPassword sets the password for encrypted entries, used as its bytes
// (UTF-8). Listing an archive needs no password.
func WithPassword(password string) ReaderOption {
	return func(c *readerConfig) { c.password = password }
}

// WithoutChecksum stops entry readers from checking CRC-32. Sizes are still
// checked, and so is the authentication code of a WinZip AES entry.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.skipChecksum = true }
}

// WithNameDecoder sets how names and comments not marked as UTF-8 are decoded.
// The default is IBM code page 437.
func WithNameDecoder(decode func([]byte) string) ReaderOption {
	return func(c *readerConfig) { c.decodeName = decode }
}

// Reader reads an archive. Its methods, and reads of different or the same
// entries, may run concurrently.
type Reader struct {
	src    core.Source
	mem    []byte // the whole input, for OpenBytes
	cfg    readerConfig
	closer io.Closer

	dirStart, dirSize int64
	shift             int64    // bytes in front of the archive that its offsets do not count
	count             uint64   // entries, as the end records declare
	zip64             bool     // the count is from the ZIP64 record
	dir               []byte   // the central directory, unless lazy
	entries           []*Entry // unless lazy
	offsets           []int64  // lazy, when the directory is not in offset order: sorted
	rawComment        []byte
	damage            damageLog
	recoverySteps     int64 // bytes recovery looked at in memory, for the tests
}

// NewReader opens the archive held in the first size bytes of r. It finds the
// central directory and checks all of it, including that no two entries
// overlap, before it returns. Data in front of the archive, such as a
// self-extractor stub, is allowed.
//
// The Reader is nil when there is an error, with one exception, in all the
// constructors. With WithRecovery, if the scan goes past WithMaxRecoveryBytes,
// both are returned: a usable Reader of the entries found up to then, which may
// be none, and the *LimitError, which matches ErrLimit. The Reader is not the
// whole archive: the last record of its Damage, as returned, is a SearchCut. A
// caller that wants only complete results need do no more than check the error.
func NewReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return NewReaderContext(context.Background(), r, size, opts...)
}

// NewReaderContext is NewReader, stopping with ctx's error when ctx is done.
func NewReaderContext(ctx context.Context, r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return newReader(ctx, r, nil, size, opts)
}

// OpenBytes opens an archive held in memory. b must not change while the Reader
// or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) (*Reader, error) {
	return newReader(context.Background(), bytes.NewReader(b), b, int64(len(b)), opts)
}

// OpenFile opens the archive in the named file. Close releases the file.
//
// The one Reader that comes with an error (see NewReader) has the file open:
// the caller must Close it like any other. So close whatever is not nil. With
// every other error the Reader is nil and the file is already closed.
func OpenFile(path string, opts ...ReaderOption) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var r *Reader
	info, err := f.Stat()
	if err == nil {
		r, err = NewReader(f, info.Size(), opts...)
	}
	if r == nil {
		f.Close()
		return nil, err
	}
	r.closer = f
	return r, err
}

// Probe reports whether r looks like a ZIP archive: it has an end of central
// directory record, or starts with a local file header. It reads a bounded
// amount and does not check the archive; unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	if r == nil || size < 4 {
		return false
	}
	src := core.Source{R: r, Size: size, Format: format}
	var head [4]byte
	if src.ReadFull(head[:], 0, "a signature") == nil && le32(head[:]) == sigLocal {
		return true
	}
	_, _, err := findEnd(src)
	return err == nil
}

// Close releases the file opened by OpenFile; for other readers it does nothing.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	return r.closer.Close()
}

// Entries iterates over the entries in central directory order (for recovered
// entries, archive order), duplicates included. It can be called again. An
// error ends the iteration and comes with a nil Entry.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		if !r.cfg.lazy {
			for _, e := range r.entries {
				if !yield(e, nil) {
					return
				}
			}
			return
		}
		if err := r.lazyEntries(yield); err != nil {
			yield(nil, err)
		}
	}
}

// Comment returns the decoded archive comment: as UTF-8 when it is valid UTF-8,
// else with the decoder used for names that are not marked as UTF-8.
func (r *Reader) Comment() string {
	if utf8.Valid(r.rawComment) {
		return string(r.rawComment)
	}
	return r.cfg.decodeLegacy(r.rawComment)
}

// RawComment returns the archive comment's stored bytes.
func (r *Reader) RawComment() []byte {
	return bytes.Clone(r.rawComment)
}

// Damage lists what recovery found, in the order it was found, including damage
// met later while reading entries. It is empty for a clean archive and without
// WithRecovery.
func (r *Reader) Damage() []Damage {
	r.damage.mu.Lock()
	defer r.damage.mu.Unlock()
	return slices.Clone(r.damage.list)
}

// DamageKind classifies a Damage record.
type DamageKind uint8

// The kinds of damage.
const (
	// DirectoryUnusable: the central directory could not be used, and entries
	// were found from the local headers.
	DirectoryUnusable DamageKind = iota + 1
	// SkippedBytes: a range of bytes that belongs to no entry was passed over.
	SkippedBytes
	// DamagedEntry: an entry's data did not decode, or its size or CRC-32 is
	// wrong. Reading it returns the error as usual.
	DamagedEntry
	// Truncated: the input ends early.
	Truncated
	// SearchCut: the scan stopped at WithMaxRecoveryBytes. Entries from Offset
	// on may be missing; Length is the rest of the input, or zero where a
	// StreamReader does not know it. Err is the *LimitError.
	//
	// A Reader also records one, without an error of its own, when it gives up
	// looking for where stored entries with damaged data descriptors end: such
	// searches that find nothing are allowed a few passes over the input in all.
	// The scan goes on, but from Offset, the first entry not fully looked for,
	// stored entries of that kind may be missing. Its *LimitError names
	// "StoredSearch", which no option raises. If nothing at all was found, there
	// is no Reader, and the constructor's error matches ErrLimit as well.
	SearchCut
)

// Damage is one thing recovery found wrong.
type Damage struct {
	Kind   DamageKind
	Offset int64  // where it starts in the archive
	Length int64  // bytes affected; may be zero
	Name   string // the entry concerned; empty if none
	Err    error  // what was wrong
}

// Entry is an entry of an archive being read.
type Entry struct {
	Header
	// Offset is where the entry's local header starts in the input.
	Offset int64

	r  *Reader
	st stored
}

// Open returns the entry's content, decrypted and decompressed. The last read
// checks the size and CRC-32. The caller closes it. Close may be called while a
// Read is running: it does not wait, and that Read may still give data or an
// error. A second Close does nothing and returns nil, and a Read after Close
// returns an error matching fs.ErrClosed.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads fail with ctx's error once ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	return e.open(ctx)
}

// Append appends the entry's whole content to dst and returns the extended
// slice. It applies the same decryption, CRC-32, size and limit checks as Open;
// on error it returns dst as it was passed. When the declared size is within
// the limits and plausible for the compressed size, dst is grown at most once;
// a declared size is never trusted on its own. Decoders are pooled, so reading
// many small entries does not allocate one for each.
func (e *Entry) Append(dst []byte) ([]byte, error) {
	return e.AppendContext(context.Background(), dst)
}

// AppendContext is Append, stopping with ctx's error when ctx is done.
func (e *Entry) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	return e.appendTo(ctx, dst)
}

// OpenRaw returns the entry's CompressedSize stored bytes, neither decrypted,
// decompressed nor checksummed, so it works for any method and needs no
// password. The local header is checked against the directory first. MaxEntrySize
// and MaxTotalSize bound the stored bytes too.
func (e *Entry) OpenRaw() (io.Reader, error) {
	if e.r == nil {
		return nil, fs.ErrInvalid
	}
	return e.openRaw()
}

// String returns the name of the value: "directory", "skipped bytes", "entry", "truncated" or "search cut short",
// or "unknown" for a value that is none of the constants.
func (k DamageKind) String() string {
	names := [...]string{"directory", "skipped bytes", "entry", "truncated", "search cut short"}
	if k >= 1 && int(k)-1 < len(names) {
		return names[k-1]
	}
	return "unknown"
}
