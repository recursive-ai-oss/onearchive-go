package zip

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

const format = "zip"

// Record signatures and fixed sizes (APPNOTE 4.3).
const (
	sigLocal      = 0x04034b50
	sigDescriptor = 0x08074b50
	sigCentral    = 0x02014b50
	sigDigital    = 0x05054b50
	sigEnd        = 0x06054b50
	sigEnd64      = 0x06064b50
	sigLocator64  = 0x07064b50

	localLen     = 30
	centralLen   = 46
	endLen       = 22
	end64Len     = 56
	locator64Len = 20

	max16 = 0xffff
	max32 = 0xffffffff
)

const defaultMaxDirectorySize = 128 << 20

var le16, le32, le64 = binary.LittleEndian.Uint16, binary.LittleEndian.Uint32, binary.LittleEndian.Uint64

// stored is what reading an entry's data relies on, kept apart from the exported
// Header so that changing that does not change what is read.
type stored struct {
	name        []byte
	method      Method
	flags       uint16
	crc         uint32
	csize, size int64
	end         int64 // where the next local header or the directory starts
	cut         bool  // found by recovery: the data does not reach end as declared
	data        int64 // where recovery found the data, if not where the header says
	dosTime     uint16
	aes         aesField // zero unless a well formed WinZip AES field was read
}

// storedOf keeps what h declares about the data.
func storedOf(h *Header) stored {
	st := stored{name: h.RawName, method: h.Method, flags: h.Flags, crc: h.CRC32,
		csize: h.CompressedSize, size: h.Size, dosTime: h.DOSTime}
	if h.Method == AES {
		st.aes, _ = parseAES(h.Extra)
	}
	return st
}

// minEnd is the least offset at which the entry's data can end.
func (e *Entry) minEnd() int64 { return e.Offset + localLen + int64(len(e.st.name)) + e.st.csize }

func formatError(entry string, off int64, expected string) error {
	return &FormatError{Format: format, Entry: entry, Offset: off, Expected: expected}
}

const spannedFeature = "spanned archives"

func spanned() error { return &UnsupportedError{Format: format, Feature: spannedFeature} }

// findEnd locates the end of central directory record (APPNOTE 4.3.16): the
// last one whose comment ends with the input, else the last whose comment fits.
// It returns the record and its comment, and its offset.
func findEnd(src core.Source) ([]byte, int64, error) {
	n := min(src.Size, endLen+max16)
	if n < endLen {
		return nil, 0, &FormatError{Format: format, Offset: 0, Expected: "an end of central directory record", Err: io.ErrUnexpectedEOF}
	}
	tail := make([]byte, n)
	if err := src.ReadFull(tail, src.Size-n, "an end of central directory record"); err != nil {
		return nil, 0, err
	}
	found := -1
	for i := len(tail) - endLen; i >= 0; i-- {
		if tail[i] != 'P' || le32(tail[i:]) != sigEnd {
			continue
		}
		end := i + endLen + int(le16(tail[i+20:]))
		if end == len(tail) {
			found = i
			break
		}
		if end < len(tail) && found < 0 {
			found = i
		}
	}
	if found < 0 {
		return nil, 0, formatError("", src.Size, "an end of central directory record")
	}
	rec := tail[found : found+endLen+int(le16(tail[found+20:]))]
	return rec, src.Size - n + int64(found), nil
}

func (r *Reader) signatureAt(off int64, sig uint32) (bool, error) {
	if off < 0 || off > r.src.Size-4 {
		return false, nil
	}
	var b [4]byte
	if err := r.src.ReadFull(b[:], off, "a signature"); err != nil {
		return false, err
	}
	return le32(b[:]) == sig, nil
}

// locate reads the end records and finds the central directory.
func (r *Reader) locate() error {
	rec, at, err := findEnd(r.src)
	if err != nil {
		return err
	}
	r.rawComment = slices.Clone(rec[endLen:])
	disk, cdDisk := uint32(le16(rec[4:])), uint32(le16(rec[6:]))
	diskCount, count := uint64(le16(rec[8:])), uint64(le16(rec[10:]))
	size, off := uint64(le32(rec[12:])), uint64(le32(rec[16:]))
	end := at // where the directory ends

	located, err := r.signatureAt(at-locator64Len, sigLocator64)
	if err != nil {
		return err
	}
	if located {
		// APPNOTE 4.3.14, 4.3.15.
		var loc [locator64Len]byte
		if err := r.src.ReadFull(loc[:], at-locator64Len, "a ZIP64 locator"); err != nil {
			return err
		}
		if le32(loc[4:]) != 0 || le32(loc[16:]) > 1 {
			return spanned()
		}
		// The stored offset, or else just before the locator, which finds
		// the record when data was put in front of the archive.
		pos := core.Clamp(le64(loc[8:]))
		ok, err := r.signatureAt(pos, sigEnd64)
		if err == nil && !ok {
			pos = at - locator64Len - end64Len
			ok, err = r.signatureAt(pos, sigEnd64)
		}
		if err != nil {
			return err
		}
		if !ok || pos > at-locator64Len-end64Len {
			return formatError("", at-locator64Len, "a ZIP64 end of central directory record")
		}
		var e [end64Len]byte
		if err := r.src.ReadFull(e[:], pos, "a ZIP64 end of central directory record"); err != nil {
			return err
		}
		if n := le64(e[4:]); n < end64Len-12 || n > uint64(at-locator64Len-pos-12) {
			return formatError("", pos, "a ZIP64 record size that fits")
		}
		disk, cdDisk = le32(e[16:]), le32(e[20:])
		diskCount, count = le64(e[24:]), le64(e[32:])
		size, off = le64(e[40:]), le64(e[48:])
		end, r.zip64 = pos, true
	} else if count == max16 || size == max32 || off == max32 {
		return formatError("", at, "ZIP64 records for the values they stand for")
	}
	if disk != 0 || cdDisk != 0 {
		return spanned()
	}
	if diskCount != count {
		return formatError("", at, "the same entry count for the only disk and for the archive")
	}

	if err := core.CheckEntries(r.cfg.limits, format, count); err != nil {
		return err
	}
	if size > uint64(end) || off > uint64(end)-size {
		return formatError("", at, "a central directory before the end records")
	}
	if count > size/centralLen {
		return formatError("", at, "room in the central directory for the declared entries")
	}
	r.count, r.dirSize = count, int64(size)

	// The directory normally ends where the end records start. If it is there
	// and not where the offset says, data was put in front of the archive and
	// every offset moves by the same amount.
	r.dirStart = int64(off)
	if shift := end - int64(size) - int64(off); shift > 0 {
		ok := size == 0
		if !ok {
			if ok, err = r.signatureAt(end-int64(size), sigCentral); err != nil {
				return err
			}
		}
		if ok {
			r.shift, r.dirStart = shift, end-int64(size)
		}
	}
	return nil
}

// records calls f with each central directory record (APPNOTE 4.3.12) and its
// offset, checking their number. The record is the callee's to keep.
func (r *Reader) records(ctx context.Context, f func(rec []byte, off int64) error) error {
	var br *bufio.Reader
	if r.cfg.lazy {
		br = bufio.NewReaderSize(io.NewSectionReader(r.src.R, r.dirStart, r.dirSize), 64<<10)
	}
	bad := func(pos int64) error {
		return formatError("", r.dirStart+pos, "a central directory record")
	}
	read := func(p []byte, pos int64) error {
		_, err := io.ReadFull(br, p)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return bad(pos)
		}
		return err
	}
	var n uint64
	for pos := int64(0); pos < r.dirSize; {
		if err := ctx.Err(); err != nil {
			return err
		}
		left := r.dirSize - pos
		var head [centralLen]byte
		h := head[:min(left, centralLen)]
		if br == nil {
			h = r.dir[pos : pos+int64(len(h))]
		} else if err := read(h, pos); err != nil {
			return err
		}
		if len(h) >= 6 && le32(h) == sigDigital && int64(le16(h[4:]))+6 == left {
			break // APPNOTE 4.3.13
		}
		if len(h) < centralLen || le32(h) != sigCentral {
			return bad(pos)
		}
		length := centralLen + int64(le16(h[28:])) + int64(le16(h[30:])) + int64(le16(h[32:]))
		if length > left {
			return bad(pos)
		}
		var rec []byte
		if br == nil {
			rec = r.dir[pos : pos+length : pos+length]
		} else {
			rec = make([]byte, length)
			copy(rec, h)
			if err := read(rec[centralLen:], pos); err != nil {
				return err
			}
		}
		n++
		if err := core.CheckEntries(r.cfg.limits, format, n); err != nil {
			return err
		}
		if err := f(rec, r.dirStart+pos); err != nil {
			return err
		}
		pos += length
	}
	// Without ZIP64 some writers keep only the low 16 bits of a larger count.
	if r.zip64 && n != r.count || !r.zip64 && uint16(n) != uint16(r.count) {
		return formatError("", r.dirStart, "as many records as the end record declares")
	}
	return nil
}

// parse fills e from a central directory record at off and applies the checks
// that concern one entry. *total is the declared size of the entries before it.
func (r *Reader) parse(e *Entry, rec []byte, off int64, total *int64) error {
	nameEnd := centralLen + int(le16(rec[28:]))
	extraEnd := nameEnd + int(le16(rec[30:]))
	h := &e.Header
	h.CreatorVersion = le16(rec[4:])
	h.ReaderVersion = le16(rec[6:])
	h.Flags = le16(rec[8:])
	h.Method = Method(le16(rec[10:]))
	h.DOSTime = le16(rec[12:])
	h.DOSDate = le16(rec[14:])
	h.CRC32 = le32(rec[16:])
	h.InternalAttrs = le16(rec[36:])
	h.ExternalAttrs = le32(rec[38:])
	h.RawName = rec[centralLen:nameEnd:nameEnd]
	h.Extra = rec[nameEnd:extraEnd:extraEnd]
	h.RawComment = rec[extraEnd:len(rec):len(rec)]

	if err := core.CheckNameLength(r.cfg.limits, format, len(h.RawName)); err != nil {
		return err
	}
	h.Name = r.cfg.decodeText(h.RawName, h.Flags, h.Extra, extraUnicodePath)
	h.Comment = r.cfg.decodeText(h.RawComment, h.Flags, h.Extra, extraUnicodeComment)
	if err := core.CheckName(r.cfg.limits, format, h.Name); err != nil {
		return err
	}

	csize, size := uint64(le32(rec[20:])), uint64(le32(rec[24:]))
	offset, disk := uint64(le32(rec[42:])), uint32(le16(rec[34:]))
	if !zip64Fields(h.Extra, &size, &csize, &offset, &disk) {
		return formatError(h.Name, off, "ZIP64 values for the fields that stand for them")
	}
	if disk != 0 {
		return spanned()
	}
	if err := core.AddSize(r.cfg.limits, format, h.Name, size, total); err != nil {
		return err
	}
	// The data lies between the local header and the directory.
	room := r.dirStart - r.shift - localLen - int64(len(h.RawName))
	if room < 0 || offset > uint64(room) || csize > uint64(room)-offset {
		return formatError(h.Name, off, "a local header and data before the central directory")
	}
	h.Size, h.CompressedSize = core.Clamp(size), int64(csize)
	h.setTimes()
	if h.Mode()&fs.ModeSymlink != 0 {
		// The data is the link's target.
		if err := core.CheckNameLength(r.cfg.limits, format, int(min(size, max32>>1))); err != nil {
			return err
		}
	}
	e.Offset = int64(offset) + r.shift
	e.r = r
	e.st = storedOf(h)
	return nil
}

func overlap(e *Entry) error {
	return formatError(e.Name, e.Offset, "entries that do not overlap")
}

// load checks the whole directory: every entry, and that no two of them share
// bytes, so that reading them all reads no byte of the input twice. It keeps
// the entries unless the directory is read lazily.
func (r *Reader) load(ctx context.Context) error {
	if !r.cfg.lazy {
		limit := core.Resolve(r.cfg.maxDirectorySize, defaultMaxDirectorySize)
		if r.dirSize > limit {
			return &LimitError{Format: format, Limit: "MaxDirectorySize", Max: limit, Value: r.dirSize}
		}
		r.dir = make([]byte, r.dirSize)
		if err := r.src.ReadFull(r.dir, r.dirStart, "a central directory"); err != nil {
			return err
		}
		r.entries = make([]*Entry, 0, r.count)
	}

	var (
		total, lastOffset, lastMinEnd int64
		first                         = true
		ordered                       = true
	)
	err := r.records(ctx, func(rec []byte, off int64) error {
		e := new(Entry)
		if err := r.parse(e, rec, off, &total); err != nil {
			return err
		}
		if first && r.shift != 0 || r.cfg.recovery {
			if ok, err := r.signatureAt(e.Offset, sigLocal); err != nil || !ok {
				return errors.Join(err, formatError(e.Name, e.Offset, "a local file header"))
			}
		}
		if ordered && !first {
			switch {
			case e.Offset <= lastOffset:
				ordered = false
			case lastMinEnd > e.Offset:
				return overlap(e)
			}
		}
		first, lastOffset, lastMinEnd = false, e.Offset, e.minEnd()
		if !r.cfg.lazy {
			r.entries = append(r.entries, e)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// parse has checked that each entry ends before the directory.
	if r.cfg.lazy {
		if ordered {
			return nil
		}
		return r.indexOffsets(ctx)
	}
	sorted := r.entries
	if !ordered {
		sorted = slices.Clone(r.entries)
		slices.SortFunc(sorted, func(a, b *Entry) int { return cmp.Compare(a.Offset, b.Offset) })
	}
	for i, e := range sorted {
		e.st.end = r.dirStart
		if i+1 < len(sorted) {
			e.st.end = sorted[i+1].Offset
		}
		if e.minEnd() > e.st.end {
			return overlap(e)
		}
	}
	return nil
}

// indexOffsets keeps the offsets of a lazy directory that is not in offset
// order, to find where each entry has to end.
func (r *Reader) indexOffsets(ctx context.Context) error {
	offsets := make([]int64, 0, r.count)
	var total int64
	err := r.records(ctx, func(rec []byte, off int64) error {
		var e Entry
		err := r.parse(&e, rec, off, &total)
		offsets = append(offsets, e.Offset)
		return err
	})
	if err != nil {
		return err
	}
	slices.Sort(offsets)
	r.offsets, total = offsets, 0
	return r.records(ctx, func(rec []byte, off int64) error {
		var e Entry
		if err := r.parse(&e, rec, off, &total); err != nil {
			return err
		}
		if e.minEnd() > r.endOf(e.Offset) {
			return overlap(&e)
		}
		return nil
	})
}

// endOf returns the first offset after off, or the directory's start. A repeated
// offset is its own end, which no entry fits.
func (r *Reader) endOf(off int64) int64 {
	i, _ := slices.BinarySearch(r.offsets, off)
	if i+1 < len(r.offsets) {
		return r.offsets[i+1]
	}
	return r.dirStart
}

var errStop = errors.New("zip: iteration stopped")

// lazyEntries reads the directory again. An entry is handed out once the next
// record has said where it ends.
func (r *Reader) lazyEntries(yield func(*Entry, error) bool) error {
	var total int64
	var pending *Entry
	err := r.records(context.Background(), func(rec []byte, off int64) error {
		e := new(Entry)
		if err := r.parse(e, rec, off, &total); err != nil {
			return err
		}
		if r.offsets != nil {
			e.st.end = r.endOf(e.Offset)
			if !yield(e, nil) {
				return errStop
			}
			return nil
		}
		if pending != nil {
			pending.st.end = e.Offset
			if !yield(pending, nil) {
				return errStop
			}
		}
		pending = e
		return nil
	})
	if err == errStop {
		return nil
	}
	if err == nil && pending != nil {
		pending.st.end = r.dirStart
		yield(pending, nil)
	}
	return err
}

func newReader(ctx context.Context, src io.ReaderAt, mem []byte, size int64, opts []ReaderOption) (*Reader, error) {
	r := &Reader{src: core.Source{R: src, Size: size, Format: format}, mem: mem}
	for _, o := range opts {
		o(&r.cfg)
	}
	if src == nil || size < 0 {
		return nil, fs.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.cfg.recovery {
		cut, err := r.recover(ctx)
		if err != nil {
			return nil, err
		}
		return r, cut
	}
	if err := r.locate(); err != nil {
		return nil, err
	}
	if err := r.load(ctx); err != nil {
		return nil, err
	}
	return r, nil
}
