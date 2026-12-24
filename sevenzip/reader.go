package sevenzip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"iter"
	"math"
	"os"
	"slices"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/sevenziphook"
)

// The defaults of the reader options and of the limits this format sets.
const (
	DefaultMaxHeaderSize         = 64 << 20
	DefaultMaxCodersPerFolder    = 32
	DefaultMaxKeyDerivationPower = 24
	DefaultMaxWindowSize         = 128 << 20
	DefaultMaxMemory             = 256 << 20
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits       Limits
	password     string
	skipChecksum bool
	maxHeader    int64
	maxCoders    int
	maxPower     int
}

// WithLimits sets the limits. The default is the zero Limits.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithPassword sets the password of encrypted folders and headers. An empty
// password, the default, is none. Without the password of an encrypted header,
// NewReader fails with a PasswordError; an archive whose header is readable is
// listed, and opening encrypted content fails.
func WithPassword(password string) ReaderOption {
	return func(c *readerConfig) { c.password = password }
}

// WithoutChecksum stops the reader from comparing content with its CRC-32. The
// CRCs of the header are always checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.skipChecksum = true }
}

// WithMaxHeaderSize bounds the header, packed or unpacked, which is held in
// memory. Zero means DefaultMaxHeaderSize and a negative value no limit.
func WithMaxHeaderSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxHeader = n }
}

// WithMaxCodersPerFolder bounds the coders of one folder. Zero means
// DefaultMaxCodersPerFolder; no folder may have more than 64.
func WithMaxCodersPerFolder(n int) ReaderOption {
	return func(c *readerConfig) { c.maxCoders = n }
}

// WithMaxKeyDerivationPower bounds the work a password costs: an archive
// declares 2^power rounds of SHA-256 for its key (7-Zip writes 19). Zero means
// DefaultMaxKeyDerivationPower, and a negative value no limit of yours: powers
// above 62 are never accepted, however high the limit. All the
// keys one Reader derives, for the different salts an archive may hold, are
// together bounded by 16 times this work.
func WithMaxKeyDerivationPower(power int) ReaderOption {
	return func(c *readerConfig) { c.maxPower = power }
}

// Entry is one entry of an archive.
type Entry struct {
	Header
	Index       int    // position in the archive's file list
	Anti        bool   // marks a deletion in an update archive; it has no content
	EmptyStream bool   // no content is stored for it
	CRC32       uint32 // of the content, if HasCRC32
	HasCRC32    bool
	// Folder is the index of the folder holding the content, or -1, and
	// FolderOffset where in the folder's content the entry starts.
	Folder       int
	FolderOffset int64

	r          *Reader
	storedSize int64 // of the data in the folder; Size is 0 for a directory
}

// Reader reads a 7z archive. Its methods, and reads of different or the same
// entries, may run concurrently.
type Reader struct {
	src    core.Source
	cfg    readerConfig
	closer io.Closer

	major, minor  byte
	headerEncoded bool
	main          streams
	packOffsets   []int64 // of each packed stream in the archive
	entries       []*Entry

	mu     sync.Mutex
	idle   []*decoder      // decoders that keep their place in a folder
	broken map[int]failure // folders whose content failed to decode

	extra int64 // output no entry holds, as counted against MaxTotalSize

	keys keyCache
}

// NewReader opens the archive in the first size bytes of r and reads its header.
func NewReader(r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	return NewReaderContext(context.Background(), r, size, opts...)
}

// NewReaderContext is NewReader, stopping with ctx's error when ctx is done.
func NewReaderContext(ctx context.Context, r io.ReaderAt, size int64, opts ...ReaderOption) (*Reader, error) {
	sr := &Reader{src: core.Source{R: r, Size: size, Format: formatName}}
	for _, o := range opts {
		o(&sr.cfg)
	}
	if err := sr.load(ctx); err != nil {
		return nil, err
	}
	return sr, nil
}

// OpenBytes opens an archive held in memory. b must not change while the Reader
// or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) (*Reader, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)), opts...)
}

// OpenFile opens the archive in the named file. Close releases the file.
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
	if err != nil {
		f.Close()
		return nil, err
	}
	r.closer = f
	return r, nil
}

// Probe reports whether r starts like a 7z archive: the signature and major
// version 0. It does not check the rest; unreadable input is reported as false.
func Probe(r io.ReaderAt, size int64) bool {
	if r == nil || size < signatureSize {
		return false
	}
	var h [signatureSize]byte
	src := core.Source{R: r, Size: size, Format: formatName}
	return src.ReadFull(h[:], 0, "a signature header") == nil && string(h[:6]) == signature && h[6] == 0
}

// Close releases the file opened by OpenFile; for other readers it does
// nothing: the source belongs to the caller.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	return r.closer.Close()
}

// Version returns the format version the archive declares.
func (r *Reader) Version() (major, minor int) { return int(r.major), int(r.minor) }

// HeaderEncoded reports whether the header is stored compressed, or encrypted.
func (r *Reader) HeaderEncoded() bool { return r.headerEncoded }

// PackPosition returns the offset of the first packed stream, counted from the
// end of the 32-byte signature header.
func (r *Reader) PackPosition() int64 { return r.main.packPos }

// PackSizes returns the sizes of the packed streams, which follow one another.
func (r *Reader) PackSizes() []int64 { return append([]int64(nil), r.main.packSizes...) }

func init() {
	sevenziphook.Encrypted = func(reader any, folder int) bool {
		r := reader.(*Reader)
		return folder < len(r.main.folders) && r.encrypted(folder)
	}
}

// Folders returns the folders. Coders (with their Properties), BindPairs and
// PackedStreams are copies; the other slices are the Reader's own and must not
// be changed.
func (r *Reader) Folders() []Folder {
	folders := append([]Folder(nil), r.main.folders...)
	for i := range folders {
		// The Reader's folders may share these with one another.
		f := &folders[i]
		f.Coders = slices.Clone(f.Coders)
		for k := range f.Coders {
			f.Coders[k].Properties = bytes.Clone(f.Coders[k].Properties)
		}
		f.BindPairs = slices.Clone(f.BindPairs)
		f.PackedStreams = slices.Clone(f.PackedStreams)
	}
	return folders
}

// Entries iterates over the entries in the order of the file list, anti items
// included. It can be called again. All errors of the header are found when the
// Reader is made: the error of the pair is always nil.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		for _, e := range r.entries {
			if !yield(e, nil) {
				return
			}
		}
	}
}

func (r *Reader) load(ctx context.Context) error {
	var h [signatureSize]byte
	if err := r.src.ReadFull(h[:], 0, "a signature header"); err != nil {
		return err
	}
	if string(h[:6]) != signature {
		return formatError(0, "", "the 7z signature")
	}
	r.major, r.minor = h[6], h[7]
	if r.major != 0 {
		return unsupported("", "format version other than 0")
	}
	le := binary.LittleEndian
	if crc32.ChecksumIEEE(h[12:]) != le.Uint32(h[8:]) {
		return &ChecksumError{Format: formatName, Offset: 8, Checksum: "start header CRC-32"}
	}
	offset, size, sum := le.Uint64(h[12:]), le.Uint64(h[20:]), le.Uint32(h[28:])
	if size == 0 {
		return ctx.Err() // an empty archive
	}
	room := uint64(r.src.Size - signatureSize)
	if offset > room || size > room-offset {
		return &FormatError{Format: formatName, Offset: r.src.Size, Expected: "the header the signature points to", Err: io.ErrUnexpectedEOF}
	}
	if err := r.checkHeaderSize(size); err != nil {
		return err
	}
	header := make([]byte, size)
	base := signatureSize + int64(offset)
	if err := r.src.ReadFull(header, base, "the header"); err != nil {
		return err
	}
	if crc32.ChecksumIEEE(header) != sum {
		return &ChecksumError{Format: formatName, Offset: base, Checksum: "header CRC-32"}
	}

	encrypted := false
	for level := 0; ; level++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := &parser{b: header, base: base, cfg: &r.cfg}
		switch p.number() {
		case idHeader:
			if err := r.parseHeader(ctx, p); err != nil {
				// A header decrypted with the wrong key is noise.
				if encrypted && errors.Is(err, ErrFormat) {
					return &PasswordError{Format: formatName, Wrong: true}
				}
				return err
			}
			return r.readLinks(ctx)
		case idEncodedHeader:
			if level == maxHeaderLevels {
				return formatError(signatureSize+int64(offset), "", "at most four encoded headers inside one another")
			}
			s := p.streamsInfo()
			if p.err != nil {
				return p.err
			}
			var err error
			var aes bool
			header, aes, err = r.decodeHeader(ctx, s)
			if err != nil {
				return err
			}
			encrypted = encrypted || aes
			base, r.headerEncoded = -1, true
		default:
			if encrypted {
				return &PasswordError{Format: formatName, Wrong: true}
			}
			return formatError(base, "", "a header or an encoded header")
		}
	}
}

func (r *Reader) checkHeaderSize(n uint64) error {
	max := core.Resolve(r.cfg.maxHeader, DefaultMaxHeaderSize)
	if n > uint64(max) {
		return &LimitError{Format: formatName, Limit: "MaxHeaderSize", Max: max, Value: core.Clamp(n)}
	}
	if int64(int(n)) != int64(n) {
		return &LimitError{Format: formatName, Limit: "MaxHeaderSize", Max: int64(^uint(0) >> 1), Value: core.Clamp(n)}
	}
	return nil
}

// decodeHeader decodes the folder of an encoded header.
func (r *Reader) decodeHeader(ctx context.Context, s *streams) (header []byte, encrypted bool, err error) {
	if len(s.folders) != 1 {
		return nil, false, formatError(-1, "", "an encoded header of one folder")
	}
	f := &s.folders[0]
	offsets, err := r.locate(s)
	if err != nil {
		return nil, false, err
	}
	for _, n := range f.UnpackSizes {
		if err := r.checkHeaderSize(uint64(n)); err != nil {
			return nil, false, err
		}
	}
	for _, n := range s.packSizes {
		if err := r.checkHeaderSize(uint64(n)); err != nil {
			return nil, false, err
		}
	}
	if err := r.addExtra(s); err != nil {
		return nil, false, err
	}
	for _, c := range f.Coders {
		encrypted = encrypted || c.Method == AES
	}
	d, err := r.newDecoder(ctx, f, offsets, s.packSizes, "")
	if err == nil {
		header = make([]byte, 0, min(f.UnpackSize, 1<<20))
		header, err = appendAll(ctx, header, d.out)
	}
	if err == nil && f.HasCRC && crc32.ChecksumIEEE(header) != f.CRC {
		err = &ChecksumError{Format: formatName, Offset: -1, Checksum: "header CRC-32"}
	}
	if err != nil && encrypted && (errors.Is(err, ErrFormat) || errors.Is(err, ErrChecksum)) {
		err = &PasswordError{Format: formatName, Wrong: true}
	}
	return header, encrypted, err
}

// appendAll appends all of src to dst, watching ctx.
func appendAll(ctx context.Context, dst []byte, src io.Reader) ([]byte, error) {
	for {
		if err := ctx.Err(); err != nil {
			return dst, err
		}
		if len(dst) == cap(dst) {
			dst = append(dst, 0)[:len(dst)]
		}
		n, err := src.Read(dst[len(dst):min(cap(dst), len(dst)+1<<16)])
		dst = dst[:len(dst)+n]
		if err == io.EOF {
			return dst, nil
		}
		if err != nil {
			return dst, err
		}
	}
}

// locate returns the offset of every packed stream and checks that they lie in
// the archive.
func (r *Reader) locate(s *streams) ([]int64, error) {
	if s.packPos > r.src.Size-signatureSize {
		return nil, formatError(-1, "", "packed streams inside the archive")
	}
	at := signatureSize + s.packPos
	offsets := make([]int64, len(s.packSizes))
	for i, n := range s.packSizes {
		if n > r.src.Size-at {
			return nil, &FormatError{Format: formatName, Offset: r.src.Size, Expected: "packed streams inside the archive", Err: io.ErrUnexpectedEOF}
		}
		offsets[i] = at
		at += n
	}
	return offsets, nil
}

// addExtra adds what decoding the folders of s produces beyond their content to
// one sum for the archive, from the sizes the header declares, and refuses the
// archive when the sum passes MaxTotalSize. A coder's output that another coder
// decompresses counts core.ReworkWeight times what it has beyond the folder's
// packed streams, since a small input can hide any amount of work there. Output
// that goes to a filter or a cipher counts once what it has beyond the folder's
// content. A folder that cannot be decoded adds nothing.
func (r *Reader) addExtra(s *streams) error {
	limit := core.Resolve(r.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
	if limit == math.MaxInt64 {
		return nil
	}
	for i := range s.folders {
		f := &s.folders[i]
		if slices.ContainsFunc(f.Coders, func(c Coder) bool { return !c.decodable() }) {
			continue
		}
		packed := int64(0) // the streams lie inside the archive: no overflow
		for _, n := range s.packSizes[f.FirstPackStream : f.FirstPackStream+len(f.PackedStreams)] {
			packed += n
		}
		// Every coder of a decodable folder has one input and one output, so
		// stream numbers are coder numbers.
		for _, b := range f.BindPairs {
			size, weight := f.UnpackSizes[b.Out]-f.UnpackSize, int64(1)
			if f.Coders[b.In].Method.decompresses() {
				size, weight = f.UnpackSizes[b.Out]-packed, core.ReworkWeight
			}
			if size <= 0 {
				continue
			}
			if size > (limit-r.extra)/weight {
				value := int64(math.MaxInt64)
				if size <= (math.MaxInt64-r.extra)/weight {
					value = r.extra + size*weight
				}
				return &LimitError{Format: formatName, Limit: "MaxTotalSize", Max: limit, Value: value}
			}
			r.extra += size * weight
		}
	}
	return nil
}

// parseHeader reads the Header record after its ID.
func (r *Reader) parseHeader(ctx context.Context, p *parser) error {
	id := p.number()
	if id == idArchiveProperties {
		for p.err == nil && p.number() != 0 {
			p.bytes(p.number())
		}
		id = p.number()
	}
	if id == idAdditionalStreamsInfo {
		p.streamsInfo() // nothing this package reads is stored there
		id = p.number()
	}
	if id == idMainStreamsInfo {
		r.main = *p.streamsInfo()
		id = p.number()
	}
	substreams := 0
	for i := range r.main.folders {
		substreams += len(r.main.folders[i].Sizes)
	}
	var files []file
	if id == idFilesInfo {
		files = p.filesInfo(substreams)
		id = p.number()
	} else if substreams != 0 {
		p.invalid("the list of files")
	}
	if id != idEnd {
		p.invalid("the end of the header")
	}
	if p.err != nil {
		return p.err
	}
	var err error
	if r.packOffsets, err = r.locate(&r.main); err != nil {
		return err
	}
	for i := range r.main.folders {
		for _, n := range r.main.folders[i].UnpackSizes {
			max := core.Resolve(r.cfg.limits.MaxTotalSize, core.DefaultMaxTotalSize)
			if n > max {
				return &LimitError{Format: formatName, Limit: "MaxTotalSize", Max: max, Value: n}
			}
		}
	}
	if err := r.addExtra(&r.main); err != nil {
		return err
	}
	return r.buildEntries(ctx, files)
}

func (r *Reader) buildEntries(ctx context.Context, files []file) error {
	entries := make([]Entry, len(files))
	r.entries = make([]*Entry, len(files))
	folder, k := 0, 0
	offset, total := int64(0), int64(0)
	for i := range files {
		if i&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		f, e := &files[i], &entries[i]
		r.entries[i] = e
		e.r, e.Index, e.Folder = r, i, -1
		e.RawName = f.raw
		e.Name = decodeName(f.raw)
		if err := core.CheckNameLength(r.cfg.limits, formatName, len(e.Name)); err != nil {
			return err
		}
		if err := core.CheckName(Limits{MaxNameLength: Unlimited, MaxNameDepth: r.cfg.limits.MaxNameDepth}, formatName, e.Name); err != nil {
			return err
		}
		e.EmptyStream, e.Anti = f.emptyStream, f.an
		if !f.emptyStream {
			for k >= len(r.main.folders[folder].Sizes) {
				folder, k, offset = folder+1, 0, 0
			}
			d := &r.main.folders[folder]
			e.Folder, e.FolderOffset = folder, offset
			e.storedSize = d.Sizes[k]
			e.Size = e.storedSize
			if c := d.CRCs[k]; c != nil {
				e.CRC32, e.HasCRC32 = *c, true
			}
			offset += e.storedSize
			k++
		}
		if f.mtime != nil {
			e.Modified = fromFiletime(*f.mtime)
		}
		if f.atime != nil {
			e.Accessed = fromFiletime(*f.atime)
		}
		if f.ctime != nil {
			e.Created = fromFiletime(*f.ctime)
		}
		var mode uint32
		if f.attr != nil {
			e.Attributes, e.HasAttributes = *f.attr, true
			if *f.attr&attrUnix != 0 {
				mode = *f.attr >> 16
				e.UnixMode, e.HasMode = mode&0o7777, true
			}
		}
		switch mode & modeType {
		case modeSymlink:
			e.Type = TypeSymlink
		case modeChar:
			e.Type = TypeChar
		case modeBlock:
			e.Type = TypeBlock
		case modeFifo:
			e.Type = TypeFifo
		case modeSocket:
			e.Type = TypeSocket
		case modeDir:
			e.Type = TypeDir
		}
		if e.Attributes&attrDirectory != 0 || f.emptyStream && !f.emptyFile {
			e.Type = TypeDir
		}
		if e.Type == TypeDir {
			e.Size = 0
		}
		if err := core.AddSize(r.cfg.limits, formatName, e.Name, uint64(e.storedSize), &total); err != nil {
			return err
		}
	}
	return nil
}

// readLinks reads the targets of symbolic links, which are their content.
func (r *Reader) readLinks(ctx context.Context) error {
	// A folder that refused the password once is not decoded again for each of
	// its links.
	refused := map[int]bool{}
	for _, e := range r.entries {
		if e.Type != TypeSymlink || e.Folder < 0 || refused[e.Folder] {
			continue
		}
		// A target may take four bytes of UTF-8 for each character a name
		// of the longest length would have.
		max := core.Resolve(int64(r.cfg.limits.MaxNameLength), core.DefaultMaxNameLength)
		if max <= math.MaxInt64/4 && e.Size > 4*max {
			return &LimitError{Format: formatName, Entry: e.Name, Limit: "MaxNameLength", Max: 4 * max, Value: e.Size}
		}
		b, err := e.AppendContext(ctx, nil)
		switch {
		case err == nil:
			e.Linkname = string(b)
		case errors.Is(err, ErrPassword):
			refused[e.Folder] = true
		case errors.Is(err, ErrUnsupported):
		default:
			return err
		}
	}
	return nil
}
