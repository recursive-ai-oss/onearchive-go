package rar

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"iter"
	"math"
	"os"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	signature  = "Rar!\x1a\x07\x01\x00"
	signature4 = "Rar!\x1a\x07\x00"

	defaultMaxSFXSize = 1 << 20
	maxCommentSize    = 1 << 20
)

// ReaderOption configures a Reader.
type ReaderOption func(*readerConfig)

type readerConfig struct {
	limits       Limits
	skipChecksum bool
	maxSFX       int64
	volumes      func(number int) (io.ReadCloser, error)
}

// WithLimits sets the limits. The default is the zero Limits.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithoutChecksum stops entry readers from verifying CRC-32 and BLAKE2sp. Sizes
// and header checksums are still checked.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.skipChecksum = true }
}

// WithMaxSFXSize bounds the self-extracting module that may precede the
// signature. Zero means the default of 1 MiB, a negative value no limit.
func WithMaxSFXSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxSFX = n }
}

// WithVolumes supplies the later volumes of a multi-volume set: open is called
// with 1 for the second volume, 2 for the third and so on, in order. The Reader
// closes what open returns. An error for which errors.Is(err, fs.ErrNotExist)
// holds, or a nil result, means the volume is missing, which is reported as
// truncation.
//
// OpenFile finds volumes by itself; NewReader and OpenBytes without this option
// have none.
func WithVolumes(open func(number int) (io.ReadCloser, error)) ReaderOption {
	return func(c *readerConfig) { c.volumes = open }
}

// source is one volume.
type source struct {
	r       io.Reader
	seeker  io.Seeker   // nil if the volume cannot seek
	ra      io.ReaderAt // nil unless data can be read in any order
	base    int64       // position of offset 0
	size    int64       // length from base, if seeker != nil
	pos     int64       // offset of the next byte
	pending []byte      // bytes read ahead by the signature search
}

// Reader reads an archive from front to back. Offsets, in entries and errors,
// count from the start of the volume, self-extracting module included.
//
// Next, Header, Entries and the content of entries that can only be read in
// order must be used by one goroutine at a time.
type Reader struct {
	cfg    readerConfig
	src    source
	owned  []io.Closer // opened by the Reader
	volume int         // of src

	header     ArchiveHeader
	haveHeader bool
	started    bool
	peeked     *block // read and not yet handled
	err        error  // final

	current        *Entry
	left           int64  // bytes of the current data area not consumed
	split          bool   // the current entry continues in the next volume
	splitName      string // its name
	entries, total int64
}

// NewReader returns a Reader of the archive that starts at r's current
// position. Nothing is read until the first call to Next or Header.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	rr := &Reader{}
	for _, o := range opts {
		o(&rr.cfg)
	}
	rr.src.r = r
	return rr
}

// OpenBytes returns a Reader of the archive in b, which must not change while
// the Reader or anything read from it is in use.
func OpenBytes(b []byte, opts ...ReaderOption) *Reader {
	return NewReader(bytes.NewReader(b), opts...)
}

// OpenFile returns a Reader of the archive in the named file. Unless WithVolumes
// is given, later volumes are the files VolumePath names. Close releases the
// files.
func OpenFile(path string, opts ...ReaderOption) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r := NewReader(f, opts...)
	r.owned = []io.Closer{f}
	if r.cfg.volumes == nil {
		r.cfg.volumes = func(number int) (io.ReadCloser, error) {
			p := VolumePath(path, number)
			if p == "" {
				return nil, fs.ErrNotExist
			}
			v, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			return v, nil
		}
	}
	return r, nil
}

// Probe reports whether r starts with a RAR 5 signature. A self-extracting
// archive is not found, nor is a RAR 4 archive; unreadable input is reported as
// false.
func Probe(r io.ReaderAt, size int64) bool {
	if r == nil || size < int64(len(signature)) {
		return false
	}
	var h [len(signature)]byte
	src := core.Source{R: r, Size: size, Format: formatName}
	return src.ReadFull(h[:], 0, "a signature") == nil && string(h[:]) == signature
}

// Close releases the files opened by OpenFile and the volumes. The source given
// to NewReader belongs to the caller and is not closed.
func (r *Reader) Close() error {
	var first error
	for _, c := range r.owned {
		if err := c.Close(); first == nil {
			first = err
		}
	}
	r.owned = nil
	return first
}

// Header returns what the main header and the archive comment say, reading them
// if nothing has yet.
func (r *Reader) Header() (ArchiveHeader, error) {
	if !r.started {
		r.err = r.start()
	}
	if !r.haveHeader {
		return ArchiveHeader{}, r.err
	}
	return r.header, nil
}

// Next returns the next entry, or io.EOF after the last one. What is left of
// the previous entry's data is passed over, into later volumes if it continues
// there. An error other than io.EOF is final.
func (r *Reader) Next() (*Entry, error) {
	return r.NextContext(context.Background())
}

// NextContext is Next, stopping with ctx's error when ctx is done. A cancelled
// Reader cannot be used further.
func (r *Reader) NextContext(ctx context.Context) (*Entry, error) {
	if r.err == nil && !r.started {
		r.err = r.start()
	}
	if r.err != nil {
		return nil, r.err
	}
	e, err := r.next(ctx)
	if err != nil {
		r.err, r.current = err, nil
		return nil, err
	}
	return e, nil
}

// Entries iterates over the entries in archive order, duplicates included, as
// Next does: it does not rewind, and continues after the last entry returned.
// An error ends the iteration and comes with a nil Entry.
func (r *Reader) Entries() iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		for {
			e, err := r.Next()
			if err == io.EOF {
				return
			}
			if !yield(e, err) || err != nil {
				return
			}
		}
	}
}

// openSource prepares for reading a volume.
func openSource(in io.Reader) source {
	s := source{r: in}
	sk, ok := in.(io.Seeker)
	if !ok {
		return s
	}
	cur, err := sk.Seek(0, io.SeekCurrent)
	if err != nil {
		return s // a pipe
	}
	end, err := sk.Seek(0, io.SeekEnd)
	if err != nil {
		return s
	}
	if _, err := sk.Seek(cur, io.SeekStart); err != nil || end <= cur {
		return s
	}
	s.seeker, s.base, s.size = sk, cur, end-cur
	s.ra, _ = in.(io.ReaderAt)
	return s
}

func (s *source) read(p []byte) (int, error) {
	if len(s.pending) > 0 {
		n := copy(p, s.pending)
		s.pending = s.pending[n:]
		s.pos += int64(n)
		return n, nil
	}
	n, err := s.r.Read(p)
	s.pos += int64(n)
	return n, err
}

// full fills p; an early end is a truncation.
func (s *source) full(p []byte, expected string) error {
	for done := 0; done < len(p); {
		n, err := s.read(p[done:])
		done += n
		if done < len(p) && err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return truncatedError(s.pos, "", expected)
			}
			return err
		}
	}
	return nil
}

// skip passes over n bytes.
func (s *source) skip(ctx context.Context, n int64, entry string) error {
	k := min(n, int64(len(s.pending)))
	s.pending = s.pending[k:]
	s.pos, n = s.pos+k, n-k
	if n == 0 {
		return nil
	}
	const expected = "the data its header declares"
	if s.seeker != nil {
		if n > s.size-s.pos {
			return truncatedError(s.size, entry, expected)
		}
		if _, err := s.seeker.Seek(s.base+s.pos+n, io.SeekStart); err != nil {
			return err
		}
		s.pos += n
		return nil
	}
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		copied, err := io.CopyN(io.Discard, s.r, min(n, 1<<20))
		s.pos, n = s.pos+copied, n-copied
		if err == io.EOF {
			return truncatedError(s.pos, entry, expected)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// findSignature reads to the end of the signature, within the size allowed to a
// self-extracting module, and returns where it starts.
func (r *Reader) findSignature() (int64, error) {
	limit := core.Resolve(r.cfg.maxSFX, defaultMaxSFXSize)
	s := &r.src
	buf := make([]byte, 0, 4096)
	var passed int64 // offset of buf[0]
	for {
		if len(buf) == cap(buf) {
			if cap(buf) < 1<<16 {
				buf = slices.Grow(buf, 1<<16-len(buf))
			} else {
				// Keep what may be the start of a signature.
				drop := len(buf) - len(signature) + 1
				passed += int64(drop)
				buf = buf[:copy(buf, buf[drop:])]
			}
		}
		n, err := s.r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		for at := 0; ; at++ {
			i := bytes.Index(buf[at:], []byte("Rar!\x1a\x07"))
			if i < 0 {
				break
			}
			at += i
			start := passed + int64(at)
			if limit != math.MaxInt64 && start > limit {
				return 0, formatError(0, "", "a RAR 5 signature within the size allowed to a self-extracting module")
			}
			if bytes.HasPrefix(buf[at:], []byte(signature4)) {
				return 0, unsupported(RAR4Archive, "", "RAR 4 archive")
			}
			if bytes.HasPrefix(buf[at:], []byte(signature)) {
				s.pending = bytes.Clone(buf[at+len(signature):])
				s.pos = start + int64(len(signature))
				return start, nil
			}
		}
		switch {
		case limit != math.MaxInt64 && passed+int64(len(buf)) > limit+int64(len(signature)):
			return 0, formatError(0, "", "a RAR 5 signature within the size allowed to a self-extracting module")
		case err == io.EOF:
			// Data that stops inside a signature is cut short; anything else
			// has no signature at all.
			if end := passed + int64(len(buf)); end == 0 || endsInSignature(buf) {
				return 0, truncatedError(end, "", "a RAR 5 signature")
			}
			return 0, formatError(0, "", "a RAR 5 signature")
		case err != nil:
			return 0, err
		}
	}
}

// endsInSignature reports that b ends with the start of a signature.
func endsInSignature(b []byte) bool {
	for n := 1; n < len(signature); n++ {
		if bytes.HasSuffix(b, []byte(signature[:n])) {
			return true
		}
	}
	return false
}

// readBlock reads the next header and checks its CRC-32. The input may end only
// where no header is required, which the end header makes nowhere.
func (r *Reader) readBlock() (*block, error) {
	s := &r.src
	b := &block{offset: s.pos}
	var head [4 + maxHeaderSizeBytes]byte
	if err := s.full(head[:5], "a header"); err != nil {
		return nil, err
	}
	n := 5
	for head[n-1]&0x80 != 0 {
		if n == len(head) {
			return nil, formatError(b.offset+4, "", "a header size of at most 3 bytes")
		}
		if err := s.full(head[n:n+1], "a header size"); err != nil {
			return nil, err
		}
		n++
	}
	f := fields{p: head[4:n]}
	size := int(f.vint())
	if size < 2 {
		return nil, formatError(b.offset+4, "", "a header of at least 2 bytes")
	}
	// The buffer grows as the header arrives, so that its size is not trusted.
	body := make([]byte, 0, min(size, 4096))
	for len(body) < size {
		body = slices.Grow(body, 1)
		k := min(cap(body), size) - len(body)
		if err := s.full(body[len(body):len(body)+k], "the whole header"); err != nil {
			// The header is at fault, not the place where the input ends.
			var short *FormatError
			if errors.As(err, &short) {
				short.Offset = b.offset
			}
			return nil, err
		}
		body = body[:len(body)+k]
	}
	if crc32.Update(crc32.ChecksumIEEE(head[4:n]), crc32.IEEETable, body) != binary.LittleEndian.Uint32(head[:]) {
		return nil, formatError(b.offset, "", "a header that matches its CRC-32")
	}
	b.data = s.pos
	if bad := b.parse(body); bad != "" {
		return nil, formatError(b.offset, "", bad)
	}
	return b, nil
}

// start reads up to the first file header of the first volume.
func (r *Reader) start() error {
	r.started = true
	r.src = openSource(r.src.r)
	at, err := r.findSignature()
	if err != nil {
		return err
	}
	h, err := r.mainHeader()
	if err != nil {
		return err
	}
	if h.VolumeNumber != 0 {
		return &UnsupportedError{Format: formatName, Feature: "a volume other than the first of its set"}
	}
	h.SignatureOffset = at
	r.header, r.haveHeader = h, true
	// The comment, if any, comes next.
	b, err := r.readBlock()
	if err != nil {
		return err
	}
	if b.kind == typeService {
		e := &Entry{}
		if bad := fileHeader(b, e); bad != "" {
			return formatError(b.offset, "", bad)
		}
		if e.Name == "CMT" && e.Method == 0 && !e.Encrypted {
			r.header.HasComment = true
			if r.header.Comment, err = r.comment(e); err != nil {
				r.header.HasComment = false
				return err
			}
			b = nil
		}
	}
	r.peeked = b
	return nil
}

// comment reads the data of a comment header.
func (r *Reader) comment(e *Entry) (string, error) {
	n := e.PackedSize
	if n > maxCommentSize {
		return "", &LimitError{Format: formatName, Limit: "MaxCommentSize", Max: maxCommentSize, Value: n}
	}
	data := make([]byte, n)
	if err := r.src.full(data, "the archive comment"); err != nil {
		return "", err
	}
	if e.HasCRC32 && !r.cfg.skipChecksum && crc32.ChecksumIEEE(data) != e.CRC32 {
		return "", &ChecksumError{Format: formatName, Offset: e.DataOffset, Checksum: "comment CRC-32"}
	}
	if i := bytes.IndexByte(data, 0); i >= 0 {
		data = data[:i]
	}
	return text(data), nil
}

// mainHeader reads the header that follows a signature.
func (r *Reader) mainHeader() (ArchiveHeader, error) {
	var h ArchiveHeader
	b, err := r.readBlock()
	switch {
	case err != nil:
		return h, err
	case b.kind == typeEncryption:
		return h, unsupported(EncryptedHeaders, "", "archive with encrypted headers")
	case b.kind != typeMain:
		return h, formatError(b.offset, "", "the main archive header")
	}
	if bad := mainHeader(b, &h); bad != "" {
		return h, formatError(b.offset, "", bad)
	}
	return h, nil
}

// nextVolume opens the volume after this one.
func (r *Reader) nextVolume() error {
	number := r.volume + 1
	missing := func() error { return truncatedError(r.src.pos, r.splitName, "the next volume") }
	if r.cfg.volumes == nil {
		return missing()
	}
	v, err := r.cfg.volumes(number)
	if errors.Is(err, fs.ErrNotExist) || err == nil && v == nil {
		return missing()
	}
	if err != nil {
		return err
	}
	r.owned = append(r.owned, v)
	r.volume, r.src = number, openSource(v)
	var head [len(signature)]byte
	if err := r.src.full(head[:], "a RAR 5 signature"); err != nil {
		return err
	}
	if string(head[:]) != signature {
		return formatError(0, "", "a RAR 5 signature")
	}
	h, err := r.mainHeader()
	if err != nil {
		return err
	}
	if !h.Volume || h.VolumeNumber != int64(number) {
		return formatError(int64(len(signature)), "", "the volume that follows in the set")
	}
	return nil
}

// nextFile passes over the current data area and returns the next file header:
// a new entry's, or the continuation of the current one. io.EOF is the end of
// the archive.
func (r *Reader) nextFile(ctx context.Context) (*block, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b := r.peeked
		r.peeked = nil
		if b == nil {
			if err := r.src.skip(ctx, r.left, r.splitName); err != nil {
				return nil, err
			}
			r.left = 0
			var err error
			if b, err = r.readBlock(); err != nil {
				return nil, err
			}
		}
		switch b.kind {
		case typeFile:
			return b, nil
		case typeEnd:
			flags := b.body.vint()
			if b.body.bad != "" {
				return nil, formatError(b.offset, "", b.body.bad)
			}
			if flags&endNotLast == 0 {
				if r.split {
					return nil, formatError(b.offset, r.splitName, "the rest of a file that continues")
				}
				return nil, io.EOF
			}
			if err := r.nextVolume(); err != nil {
				return nil, err
			}
		case typeMain, typeEncryption:
			return nil, formatError(b.offset, "", "one main header at the start of a volume")
		default:
			r.left = b.size
		}
	}
}

// continuation reads the header that continues the current entry.
func (r *Reader) continuation(b *block, e *Entry) error {
	if bad := fileHeader(b, e); bad != "" {
		return formatError(b.offset, "", bad)
	}
	if b.flags&flagFromPrev == 0 || e.Name != r.splitName {
		return formatError(b.offset, r.splitName, "the rest of a file that continues")
	}
	r.split, r.left = e.ContinuesInNextVolume, b.size
	return nil
}

func (r *Reader) next(ctx context.Context) (*Entry, error) {
	r.current = nil
	for {
		b, err := r.nextFile(ctx)
		if err != nil {
			return nil, err
		}
		if r.split {
			if err := r.continuation(b, &Entry{}); err != nil {
				return nil, err
			}
			continue
		}
		e := &Entry{r: r, FirstVolume: r.volume, volume: r.volume}
		if bad := fileHeader(b, e); bad != "" {
			return nil, formatError(b.offset, "", bad)
		}
		if b.flags&flagFromPrev != 0 {
			return nil, formatError(b.offset, e.Name, "a file that starts in this volume")
		}
		if err := r.admit(e, b.offset); err != nil {
			return nil, err
		}
		if !e.ContinuesInNextVolume {
			e.ra, e.base = r.src.ra, r.src.base
		}
		r.left, r.split, r.splitName = b.size, e.ContinuesInNextVolume, e.Name
		r.current = e
		return e, nil
	}
}

// admit checks an entry against the limits and what a stored one must satisfy.
func (r *Reader) admit(e *Entry, off int64) error {
	r.entries++
	l := r.cfg.limits
	if err := core.CheckEntries(l, formatName, uint64(r.entries)); err != nil {
		return err
	}
	if err := core.CheckNameLength(l, formatName, max(len(e.RawName), len(e.LinkTarget))); err != nil {
		return err
	}
	if err := core.CheckName(Limits{MaxNameLength: Unlimited, MaxNameDepth: l.MaxNameDepth}, formatName, e.Name); err != nil {
		return err
	}
	if err := core.AddSize(l, formatName, e.Name, uint64(e.Size), &r.total); err != nil {
		return err
	}
	whole := !e.ContinuesInNextVolume && !e.SizeUnknown && !e.Encrypted && !e.IsDir() && e.Redirection == NoRedirection
	if whole && e.Method == 0 && e.PackedSize != e.Size {
		return formatError(off, e.Name, "a stored file whose data is as long as its content")
	}
	return nil
}
