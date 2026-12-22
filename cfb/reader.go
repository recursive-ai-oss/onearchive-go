package cfb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
)

const format = "cfb"

// DefaultMaxDirectoryEntries is the bound WithMaxDirectoryEntries replaces.
const DefaultMaxDirectoryEntries = 262_144

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits     Limits
	maxEntries int // directory entries

	recovery    bool
	maxRecovery int64
}

// WithLimits sets the limits. The default is the zero Limits.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithMaxDirectoryEntries bounds the 128-byte slots of the directory, unused
// ones included, which the Reader reads and holds while it is made. Zero means
// DefaultMaxDirectoryEntries, a negative value no limit.
func WithMaxDirectoryEntries(n int) ReaderOption {
	return func(c *readerConfig) { c.maxEntries = n }
}

// Header holds the fields of the file header ([MS-CFB] 2.2).
type Header struct {
	CLSID                CLSID  // reserved; not checked
	MinorVersion         uint16 // not checked
	MajorVersion         uint16 // 3 or 4
	SectorSize           int    // 512 or 4096
	MiniSectorSize       int    // 64
	MiniStreamCutoff     uint32 // 4096
	DirectorySectors     uint32 // not checked; 0 in version 3
	FATSectors           uint32
	FirstDirectorySector uint32
	TransactionSignature uint32 // not checked
	FirstMiniFATSector   uint32
	MiniFATSectors       uint32
	FirstDIFATSector     uint32
	DIFATSectors         uint32
	DIFAT                [109]uint32 // where the first FAT sectors are
}

// Reader reads a compound file. It and its entries are safe for concurrent use,
// as far as the input's ReadAt is, which io.ReaderAt requires. Streams are
// independent of each other; one stream's Read and Seek share a position.
type Reader struct {
	src        core.Source
	closer     io.Closer
	header     Header
	sectorSize int64
	fat        []uint32
	miniFAT    []uint32
	miniStream []uint32 // the sectors of the mini stream, in order
	root       *Entry
	damage     []Damage // what recovery found

	unreachable []*Entry // in directory order
}

// NewReader opens the compound file held in the first size bytes of r. It reads
// the header, the allocation tables and the directory and checks all of them,
// and applies the limits, before it returns. r must stay usable while the
// Reader or a stream is. With WithRecovery a file that fails the checks is read
// again leniently.
//
// The Reader is nil when there is an error, with one exception, in all the
// constructors. With WithRecovery, if the search goes past
// WithMaxRecoveryBytes, both are returned: a usable Reader of what was found up
// to then, which may be nothing but an empty root, and the *LimitError, which
// matches ErrLimit. The Reader is not the whole file: the last record of its
// Damage is a SearchCut. A caller that wants only complete results need do no
// more than check the error.
func NewReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return NewReaderContext(context.Background(), r, size, opts...)
}

// NewReaderContext is NewReader, stopping with ctx's error when ctx is done.
func NewReaderContext(ctx context.Context, r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	var c readerConfig
	for _, o := range opts {
		o(&c)
	}
	rd := &Reader{src: core.Source{R: r, Size: size, Format: format}}
	err := rd.load(ctx, &c)
	var cut error // the search stopped at its limit, and rd holds what it found
	if c.recovery && errors.Is(err, ErrFormat) {
		rd = &Reader{src: rd.src}
		cut, err = rd.recoverFile(ctx, &c, err)
	}
	if err != nil {
		return nil, err
	}
	return rd, cut
}

// OpenBytes opens a compound file held in memory. b must not change while the
// Reader or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) (*Reader, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)), opts...)
}

// OpenFile opens the compound file at path. Close releases the file.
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

// Probe reports whether r starts with the compound file signature. It reads
// eight bytes and checks nothing else; unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	var b [len(signature)]byte
	s := core.Source{R: r, Size: size, Format: format}
	return s.ReadFull(b[:], 0, "signature") == nil && string(b[:]) == signature
}

// Close releases the file opened by OpenFile, after which its streams can no
// longer be read. For other readers it does nothing: the input is the caller's.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	return r.closer.Close()
}

// Root returns the root storage, which holds everything in the file.
func (r *Reader) Root() *Entry { return r.root }

// Unreachable lists the entries of the directory that are in use and that no
// sibling or child link leads to, in directory order. [MS-CFB] 2.6.4 has every
// entry in the tree of its storage, so a file with any is wrong, but the rest
// of it reads, and it opens without an error and without a Damage record. It is
// empty for a sound file.
//
// Such an entry is not part of the tree: no Children, All or Lookup finds it,
// Parent is nil, and CopyFrom leaves it out. The list is flat. A storage in it
// has no Children; what it held, if nothing else leads there either, is listed
// beside it, and ChildID, LeftID and RightID say how they were linked.
//
// A stream is read with Open or Append. Its chain is checked like any other,
// after those of the tree and in directory order, so of two that share a sector
// only the first can be read. If the chain is broken or shared, the size is one
// the format does not allow, the stream has a child, or it goes past
// MaxEntrySize or MaxTotalSize, Open and Append return that error; Size is what
// the directory states. These entries do not count towards MaxEntries:
// WithMaxDirectoryEntries bounds them.
//
// With WithRecovery, a file that had to be recovered has none: recovery
// attaches what it finds to the root. An invalid type, name or colour is refused
// without recovery wherever it is.
func (r *Reader) Unreachable() []*Entry { return slices.Clone(r.unreachable) }

// Header returns a copy of the file header's fields.
func (r *Reader) Header() Header { return r.header }

// offset is where a sector starts: the header takes the place of one sector
// ([MS-CFB] 2.3).
func (r *Reader) offset(sector uint32) int64 {
	return (int64(sector) + 1) * r.sectorSize
}

// timeOf converts a FILETIME. Zero means not recorded, and values past the year
// 9999 give the zero Time too.
func timeOf(ft uint64) time.Time {
	const (
		ticksPerSecond = 10_000_000
		unixEpoch      = 11_644_473_600 // seconds from 1601 to 1970
		end            = 265_046_774_400 * ticksPerSecond
	)
	if ft == 0 || ft >= end {
		return time.Time{}
	}
	return time.Unix(int64(ft/ticksPerSecond)-unixEpoch, int64(ft%ticksPerSecond)*100).UTC()
}
