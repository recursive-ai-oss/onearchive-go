package tar

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/stream"
)

// DefaultRecordSize is the record size a Writer pads to by default: 20 blocks,
// as tar tools do.
const DefaultRecordSize = 20 * blockSize

// The largest values of the octal fields: 7 and 11 digits.
const (
	maxOctal7  = 1<<21 - 1
	maxOctal11 = 1<<33 - 1
)

// WriterOption configures a Writer.
type WriterOption func(*writerConfig)

type writerConfig struct {
	format     Format
	recordSize int
}

// WithFormat sets the dialect: FormatPAX (the default) or FormatUSTAR. Any
// other is reported by the first call that writes.
//
// FormatPAX writes ustar headers, with an extended header in front of an entry
// only for what they cannot hold. FormatUSTAR refuses such entries.
func WithFormat(f Format) WriterOption {
	return func(c *writerConfig) { c.format = f }
}

// WithRecordSize sets the size the archive is padded to a multiple of. The
// default is DefaultRecordSize; 512 adds no padding. A value that is not a
// positive multiple of 512 is reported by the first call that writes.
func WithRecordSize(n int) WriterOption {
	return func(c *writerConfig) { c.recordSize = n }
}

// Writer writes an archive, in the order of the calls, to output that need not
// seek. It is not safe for concurrent use. The same calls and options give the
// same bytes.
//
// One entry is written at a time: starting another, or closing the Writer,
// closes the one still open and reports its error. A Header passed to a method
// is neither changed nor retained.
type Writer struct {
	cfg     writerConfig
	w       io.Writer
	written int64
	open    *entryWriter
	err     error // final
	closed  bool
	block   [blockSize]byte
}

// NewWriter returns a Writer on w. Close must be called to end the archive.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	tw := &Writer{w: w, cfg: writerConfig{format: FormatPAX, recordSize: DefaultRecordSize}}
	for _, o := range opts {
		o(&tw.cfg)
	}
	switch {
	case tw.cfg.format != FormatPAX && tw.cfg.format != FormatUSTAR:
		tw.err = core.Invalid(fmt.Errorf("tar: format %v is not written", tw.cfg.format))
	case tw.cfg.recordSize <= 0 || tw.cfg.recordSize%blockSize != 0:
		tw.err = core.Invalid(fmt.Errorf("tar: record size %d is not a positive multiple of 512", tw.cfg.recordSize))
	}
	return tw
}

var errWriterClosed = errors.New("tar: write to a closed writer or entry")

// Create starts an entry whose content is then written to the result. Zero,
// TypeReg, TypeContiguous and TypeGNUSparse are written as regular files, with
// all their content; the other named types as they are; anything else is
// refused. A regular
// file takes exactly h.Size bytes, which must be known here because it goes in
// front of them; closing the result earlier is an error that leaves the archive
// unusable. Other entries take no content.
func (w *Writer) Create(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	return w.create(h, h.Size)
}

// Add writes a whole entry. The entry's size is len(data); h.Size is ignored.
// Only regular files may have data.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A Writer
// cancelled inside an entry cannot be used further.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) (err error) {
	defer w.mark(&err)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > 0 && !isFile(h) {
		return headerError(h, "only a regular file has content")
	}
	e, err := w.create(h, int64(len(data)))
	if err != nil {
		return err
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			w.err, w.open = err, nil
			return err
		}
		n := min(len(data), 1<<20)
		if _, err := e.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return e.Close()
}

// WriteGlobal writes a pax global header: records that hold for the entries
// after it, until a later one replaces them; an empty value removes a record.
// They are written in the order of their keys. The keys that PaxRecords of a
// Header cannot set are skipped, and with none left nothing is written. ustar
// cannot hold them: that is ErrHeader, and leaves the Writer usable.
func (w *Writer) WriteGlobal(records map[string]string) (err error) {
	defer w.mark(&err)
	if w.closed {
		return errWriterClosed
	}
	if err := w.finishEntry(); err != nil {
		return err
	}
	if w.err != nil {
		return w.err
	}
	var data []byte
	for _, k := range slices.Sorted(maps.Keys(records)) {
		if modelled[k] || strings.HasPrefix(k, "GNU.sparse.") {
			continue
		}
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return core.HeaderError("tar", "global record key %s", strconv.Quote(k))
		}
		data = appendRecord(data, k, records[k])
	}
	if len(data) == 0 {
		return nil
	}
	if w.cfg.format == FormatUSTAR {
		return core.HeaderError("tar", "ustar holds no pax global records")
	}
	return w.extendedHeader('g', data)
}

// Close ends the archive with two zero blocks and the padding of the last
// record. It does not close the underlying writer. Further calls return the
// same result.
func (w *Writer) Close() error {
	if w.closed {
		return w.err
	}
	if err := w.finishEntry(); err != nil {
		return err
	}
	if w.err != nil {
		return w.err
	}
	size := int64(w.cfg.recordSize)
	end := w.written + 2*blockSize
	if rest := end % size; rest != 0 {
		end += size - rest
	}
	if err := w.zeros(end - w.written); err != nil {
		return err
	}
	w.closed = true
	return nil
}

func (w *Writer) write(p []byte) error {
	n, err := w.w.Write(p)
	w.written += int64(n)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
	}
	return err
}

var zeroBlocks [16 * blockSize]byte

func (w *Writer) zeros(n int64) error {
	for n > 0 {
		m := min(n, int64(len(zeroBlocks)))
		if err := w.write(zeroBlocks[:m]); err != nil {
			return err
		}
		n -= m
	}
	return nil
}

func (w *Writer) finishEntry() error {
	if w.open == nil {
		return nil
	}
	return w.open.Close()
}

func isFile(h *Header) bool {
	switch h.Type {
	case 0, TypeReg, TypeContiguous, TypeGNUSparse:
		return !strings.HasSuffix(h.Name, "/")
	}
	return false
}

func headerError(h *Header, reason string) error {
	return core.HeaderError("tar", "entry %s: %s", strconv.Quote(h.Name), reason)
}

func (w *Writer) create(h *Header, size int64) (*entryWriter, error) {
	if w.closed {
		return nil, errWriterClosed
	}
	if err := w.finishEntry(); err != nil {
		return nil, err
	}
	if w.err != nil {
		return nil, w.err
	}
	if !isFile(h) {
		size = 0
	}
	// Everything is checked and encoded before anything is written, so that a
	// refused header leaves the archive as it was.
	main, extended, err := w.encode(h, size)
	if err != nil {
		return nil, err
	}
	if len(extended) > 0 {
		if err := w.extendedHeader('x', extended); err != nil {
			return nil, err
		}
	}
	if err := w.write(main[:]); err != nil {
		return nil, err
	}
	w.open = &entryWriter{w: w, name: h.Name, left: size, pad: padding(size)}
	return w.open, nil
}

func (w *Writer) extendedHeader(typ byte, data []byte) error {
	b := &w.block
	*b = [blockSize]byte{}
	copy(b[0:100], "././@PaxHeader")
	putOctal(b[100:108], 0o644)
	putOctal(b[108:116], 0)
	putOctal(b[116:124], 0)
	putOctal(b[124:136], int64(len(data)))
	putOctal(b[136:148], 0)
	b[156] = typ
	copy(b[257:265], "ustar\x0000")
	putOctal(b[329:337], 0)
	putOctal(b[337:345], 0)
	seal(b)
	if err := w.write(b[:]); err != nil {
		return err
	}
	if err := w.write(data); err != nil {
		return err
	}
	return w.zeros(padding(int64(len(data))))
}

// modelled are the pax keys a Writer derives from the header.
var modelled = map[string]bool{
	"path": true, "linkpath": true, "size": true, "uid": true, "gid": true,
	"uname": true, "gname": true, "mtime": true, "atime": true, "ctime": true,
	"charset": true, "hdrcharset": true,
}

// encode returns the header block of an entry and the data of the extended
// header it needs, if any.
func (w *Writer) encode(h *Header, size int64) (*[blockSize]byte, []byte, error) {
	ustar := w.cfg.format == FormatUSTAR
	records := map[string]string{}
	fail := func(reason string) (*[blockSize]byte, []byte, error) {
		return nil, nil, headerError(h, reason)
	}

	typ := h.Type
	switch {
	case h.IsDir():
		typ = TypeDir
	case isFile(h):
		typ = TypeReg
	case typ != TypeLink && typ != TypeSymlink && typ != TypeChar && typ != TypeBlock && typ != TypeFifo:
		return fail("type " + strconv.QuoteRune(rune(typ)) + " is not written")
	}
	if h.Name == "" {
		return fail("empty name")
	}
	for _, s := range []string{h.Name, h.Linkname, h.Uname, h.Gname} {
		if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
			return fail("a name is not UTF-8 or contains NUL")
		}
	}
	// The bytes to store, which need not be UTF-8 when they are the ones read.
	name := string(stream.StoredName(h.Name, h.RawName))
	linkname := string(stream.StoredName(h.Linkname, h.RawLinkname))
	if typ == TypeDir && !strings.HasSuffix(name, "/") {
		name += "/"
	}
	if size < 0 {
		return fail("negative size")
	}
	if h.UID < 0 || h.GID < 0 {
		return fail("negative user or group id")
	}

	b := &w.block
	*b = [blockSize]byte{}

	switch {
	case ustar && len(name) > 100:
		// The name is split at the leftmost '/' that leaves at most 100 bytes
		// after it (POSIX pax, "ustar Interchange Format").
		from := len(name) - 101
		i := strings.IndexByte(name[from:], '/') + from
		if i < from || i == 0 || i > 155 || i == len(name)-1 {
			return fail("name does not fit the ustar name and prefix fields")
		}
		copy(b[345:500], name[:i])
		copy(b[0:100], name[i+1:])
	default:
		// Bytes that are not UTF-8 go into the header itself when they fit, as
		// they were before they were read.
		if !ustar && (len(name) > 100 || !isASCII(name) && utf8.ValidString(name)) {
			records["path"] = name
		}
		putText(b[0:100], name)
	}
	for _, f := range []struct {
		field      []byte
		limit      int
		key, value string
	}{
		{b[157:257], 100, "linkpath", linkname},
		{b[265:297], 31, "uname", h.Uname},
		{b[297:329], 31, "gname", h.Gname},
	} {
		if len(f.value) > f.limit || !isASCII(f.value) && utf8.ValidString(f.value) {
			if ustar {
				return fail(f.key + " does not fit ustar")
			}
			records[f.key] = f.value
		}
		putText(f.field[:f.limit], f.value)
	}

	mode := h.UnixMode & 0o7777
	if h.UnixMode == 0 {
		switch typ {
		case TypeDir:
			mode = 0o755
		case TypeSymlink:
			mode = 0o777
		default:
			mode = 0o644
		}
	}
	putOctal(b[100:108], mode)
	for _, f := range []struct {
		field    []byte
		key      string
		value    int64
		maxValue int64
	}{
		{b[108:116], "uid", h.UID, maxOctal7},
		{b[116:124], "gid", h.GID, maxOctal7},
		{b[124:136], "size", size, maxOctal11},
	} {
		if f.value > f.maxValue {
			if ustar {
				return fail(f.key + " does not fit ustar")
			}
			records[f.key] = strconv.FormatInt(f.value, 10)
			f.value = 0
		}
		putOctal(f.field, f.value)
	}

	var mtime int64
	if t := h.Modified; !t.IsZero() {
		mtime = t.Unix() // the floor
		fits := mtime >= 0 && mtime <= maxOctal11
		switch {
		case ustar && !fits:
			return fail("modification time does not fit ustar")
		case !ustar && (!fits || t.Nanosecond() != 0):
			if !validSeconds(mtime) {
				return fail("modification time out of range")
			}
			records["mtime"] = formatTime(t)
		}
		if !fits {
			mtime = 0
		}
	}
	putOctal(b[136:148], mtime)
	if !ustar {
		for _, f := range []struct {
			key string
			t   time.Time
		}{{"atime", h.Accessed}, {"ctime", h.Changed}} {
			if !f.t.IsZero() {
				if !validSeconds(f.t.Unix()) {
					return fail(f.key + " out of range")
				}
				records[f.key] = formatTime(f.t)
			}
		}
	}

	b[156] = byte(typ)
	copy(b[257:265], "ustar\x0000")
	var major, minor int64
	if typ == TypeChar || typ == TypeBlock {
		major, minor = h.DevMajor, h.DevMinor
		if major < 0 || minor < 0 || major > maxOctal7 || minor > maxOctal7 {
			return fail("device number out of range")
		}
	}
	putOctal(b[329:337], major)
	putOctal(b[337:345], minor)
	seal(b)

	for k, v := range h.PaxRecords {
		if v == "" || modelled[k] || strings.HasPrefix(k, "GNU.sparse.") {
			continue
		}
		if ustar {
			return fail("ustar has no pax records")
		}
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return fail("invalid pax record key")
		}
		records[k] = v
	}
	// POSIX pax, "hdrcharset": the path records are not UTF-8.
	if !utf8.ValidString(records["path"]) || !utf8.ValidString(records["linkpath"]) {
		records["hdrcharset"] = "BINARY"
	}
	keys := make([]string, 0, len(records))
	for k := range records {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var extended []byte
	for _, k := range keys {
		extended = appendRecord(extended, k, records[k])
	}
	if int64(len(extended)) > maxOctal11 {
		return fail("pax records too large")
	}
	// The extended header is built in w.block, so hand out a copy.
	main := *b
	return &main, extended, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// putText copies as much of s as fits field, cut between characters.
func putText(field []byte, s string) {
	if len(s) > len(field) {
		n := len(field)
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	copy(field, s)
}

// putOctal writes v, which fits, as len(field)-1 octal digits and a NUL.
func putOctal(field []byte, v int64) {
	for i := len(field) - 2; i >= 0; i-- {
		field[i] = byte('0' + v&7)
		v >>= 3
	}
	field[len(field)-1] = 0
}

// seal stores the checksum: six octal digits, NUL, space.
func seal(b *[blockSize]byte) {
	sum, _ := checksums(b)
	putOctal(b[148:155], sum)
	b[155] = ' '
}

// formatTime writes a pax time, without trailing zeros in the fraction.
func formatTime(t time.Time) string {
	sec, nsec := t.Unix(), int64(t.Nanosecond())
	sign := ""
	if sec < 0 {
		sign = "-"
		if nsec != 0 {
			sec, nsec = sec+1, 1e9-nsec
		}
		sec = -sec
	}
	s := sign + strconv.FormatInt(sec, 10)
	if nsec == 0 {
		return s
	}
	return s + "." + strings.TrimRight(strconv.FormatInt(1e9+nsec, 10)[1:], "0")
}

// appendRecord appends "length key=value\n", the length counting itself.
func appendRecord(dst []byte, key, value string) []byte {
	n := len(key) + len(value) + 3 // space, '=' and newline
	total := n + len(strconv.Itoa(n))
	total = n + len(strconv.Itoa(total))
	dst = strconv.AppendInt(dst, int64(total), 10)
	dst = append(dst, ' ')
	dst = append(dst, key...)
	dst = append(dst, '=')
	dst = append(dst, value...)
	return append(dst, '\n')
}

// entryWriter takes the content of one entry.
type entryWriter struct {
	w      *Writer
	name   string
	left   int64
	pad    int64
	closed bool
	err    error
}

// Write implements io.Writer.
func (e *entryWriter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errWriterClosed
	}
	if e.w.err != nil {
		return 0, e.w.err
	}
	var tooLong error
	if int64(len(p)) > e.left {
		p, tooLong = p[:e.left], ErrWriteTooLong
	}
	if len(p) > 0 {
		if err := e.w.write(p); err != nil {
			return 0, err
		}
		e.left -= int64(len(p))
	}
	return len(p), tooLong
}

// Close pads the content to a whole block.
func (e *entryWriter) Close() error {
	if e.closed {
		return e.err
	}
	e.closed = true
	if e.w.open == e {
		e.w.open = nil
	}
	switch {
	case e.w.err != nil:
		e.err = e.w.err
	case e.left > 0:
		e.err = fmt.Errorf("tar: entry %q closed %d bytes short of its size: %w", e.name, e.left, io.ErrUnexpectedEOF)
		e.w.err = e.err
	default:
		e.err = e.w.zeros(e.pad)
	}
	return e.err
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (w *Writer) mark(err *error) {
	if w.err == nil && !w.closed {
		*err = core.Refused(*err)
	}
}
