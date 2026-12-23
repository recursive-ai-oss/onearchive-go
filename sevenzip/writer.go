package sevenzip

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/zstd"
)

// The defaults of the writer options.
const (
	DefaultLevel                    = 5
	DefaultSolidBlockSize     int64 = 2 << 30
	DefaultKeyDerivationPower       = 19 // what 7-Zip writes
	DefaultMaxBufferedSize    int64 = 2 << 30
)

const (
	maxWritePower = 24
	holdBack      = 16 << 20 // content kept to learn a folder's size
	headBytes     = 4096     // what the automatic filter looks at
)

// Filter is a reversible transform a Writer applies to content before it is
// compressed.
type Filter uint8

// The filters. FilterAuto, the default, gives ELF and PE executables the branch
// converter of their instruction set and everything else none.
const (
	FilterAuto Filter = iota
	FilterNone
	FilterDelta
	FilterX86
	FilterPowerPC
	FilterIA64
	FilterARM
	FilterARMThumb
	FilterSPARC
	FilterARM64
	FilterRISCV
)

var filterMethods = [...]struct {
	method Method
	arch   filter.Arch
}{
	FilterX86:      {BCJX86, filter.X86},
	FilterPowerPC:  {BCJPowerPC, filter.PowerPC},
	FilterIA64:     {BCJIA64, filter.IA64},
	FilterARM:      {BCJARM, filter.ARM},
	FilterARMThumb: {BCJARMThumb, filter.ARMThumb},
	FilterSPARC:    {BCJSPARC, filter.SPARC},
	FilterARM64:    {BCJARM64, filter.ARM64},
	FilterRISCV:    {BCJRISCV, filter.RISCV},
}

// WriterOption configures a Writer. A wrong value is returned by every method
// that writes, Close included, whatever the entries are.
type WriterOption func(*writerConfig)

type writerConfig struct {
	method        Method
	level         int
	filter        Filter
	delta         int
	dictionary    uint32
	lzmaSet       bool
	lzmaPreset    int
	lzmaOptions   []lzma.WriterOption
	ppmdOrder     int
	ppmdMemory    uint32
	solid         bool
	blockSize     int64
	fileCount     int
	encodeHeader  bool
	password      string
	encrypt       bool // WithEncryption was given
	encryptHeader bool
	power         int
	random        io.Reader
	maxBuffered   int64
}

// WithMethod sets the compression method: Copy, LZMA, LZMA2 (the default),
// Deflate, Deflate64, BZip2, PPMd or Zstandard. Standard 7-Zip builds cannot read
// Zstandard. Other methods are an UnsupportedError.
func WithMethod(m Method) WriterOption { return func(c *writerConfig) { c.method = m } }

// WithLevel sets the level from 0 to 9, with the meaning of 7-Zip's -mx.
// Level 0 stores the content with Copy, whatever the method. The default is
// DefaultLevel.
func WithLevel(level int) WriterOption { return func(c *writerConfig) { c.level = level } }

// WithFilter sets the filter. The default is FilterAuto, which means none with
// Copy.
func WithFilter(f Filter) WriterOption { return func(c *writerConfig) { c.filter = f } }

// WithDeltaDistance sets the distance of FilterDelta, 1 to 256. Default 1.
func WithDeltaDistance(n int) WriterOption { return func(c *writerConfig) { c.delta = n } }

// WithDictionarySize sets the LZMA or LZMA2 dictionary in place of the level's.
// Zero keeps the level's; otherwise it is 4096 bytes to 768 MiB. A folder whose
// content is known to be smaller gets a smaller one. Setting it together with
// WithLZMA is refused.
func WithDictionarySize(n uint32) WriterOption { return func(c *writerConfig) { c.dictionary = n } }

// WithLZMA replaces the whole LZMA or LZMA2 configuration the level stands for
// with a preset and options of package lzma. lzma.WithDictionarySize sets the
// dictionary; this package's WithDictionarySize cannot be given too.
func WithLZMA(preset int, opts ...lzma.WriterOption) WriterOption {
	return func(c *writerConfig) { c.lzmaSet, c.lzmaPreset, c.lzmaOptions = true, preset, opts }
}

// WithPPMd sets the order, 2 to 64, and model memory of PPMd. Zero keeps what
// the level stands for; the level's memory, unlike a memory given here, is
// reduced for a folder whose content is known to be small.
func WithPPMd(order int, memory uint32) WriterOption {
	return func(c *writerConfig) { c.ppmdOrder, c.ppmdMemory = order, memory }
}

// WithoutSolid puts every file in its own folder. By default files share
// folders, which compresses better and makes reading one file slower.
func WithoutSolid() WriterOption { return func(c *writerConfig) { c.solid = false } }

// WithSolidBlockSize sets how much content a folder takes before the next file
// starts a new one; a larger file still gets a folder of its own. Zero means
// DefaultSolidBlockSize; a negative size is refused.
func WithSolidBlockSize(n int64) WriterOption { return func(c *writerConfig) { c.blockSize = n } }

// WithSolidFileCount sets the most files a folder holds. Zero, the default, is
// no limit.
func WithSolidFileCount(n int) WriterOption { return func(c *writerConfig) { c.fileCount = n } }

// WithoutHeaderEncoding stores the header as it is. By default it is compressed
// with LZMA.
func WithoutHeaderEncoding() WriterOption { return func(c *writerConfig) { c.encodeHeader = false } }

// WithEncryption encrypts content, and the header, with AES-256 under password.
// The default is no encryption, which is asked for by leaving the option out: an
// empty password is an error matching ErrHeader and fs.ErrInvalid.
func WithEncryption(password string) WriterOption {
	return func(c *writerConfig) { c.password, c.encrypt = password, true }
}

// WithoutHeaderEncryption leaves names, sizes and times readable without the
// password.
func WithoutHeaderEncryption() WriterOption { return func(c *writerConfig) { c.encryptHeader = false } }

// WithKeyDerivationPower sets the work of deriving the key, 2^power rounds of
// SHA-256, from 0 to 24. The default is DefaultKeyDerivationPower.
func WithKeyDerivationPower(power int) WriterOption { return func(c *writerConfig) { c.power = power } }

// WithRandom sets the source of initialisation vectors, 16 bytes for each
// encrypted folder and header. The default is crypto/rand. Encrypted output
// repeats only if the source does; a predictable source weakens the encryption.
func WithRandom(r io.Reader) WriterOption { return func(c *writerConfig) { c.random = r } }

// WithMaxBufferedSize bounds the archive held in memory for an output that
// cannot seek. Zero means DefaultMaxBufferedSize and a negative value no limit.
func WithMaxBufferedSize(n int64) WriterOption {
	return func(c *writerConfig) { c.maxBuffered = n }
}

// Writer writes a 7z archive. It is not safe for concurrent use.
//
// The header follows the content and the signature header points to it, so an
// output that implements io.WriteSeeker is written as the content arrives, from
// its current position, and patched at the end; it must not be opened for
// appending. For other outputs the archive is held in memory until Close.
//
// The same entries and options give the same bytes, however the content is cut
// into writes, unless the archive is encrypted with random initialisation
// vectors.
//
// A failure to write, or content of the wrong length, is permanent. A Header
// that is refused leaves the Writer usable.
type Writer struct {
	cfg     writerConfig
	w       io.Writer
	out     *output
	key     []byte
	files   []wfile
	folders []wfolder
	packs   []int64
	folder  *folderWriter
	open    *entryWriter
	err     error
	closed  bool
}

type wfile struct {
	h           Header
	name        []byte // UTF-16LE
	empty       bool   // no stream
	mtime       uint64
	atime       uint64
	ctime       uint64
	attributes  uint32
	m, a, birth bool // which times are set
}

type wfolder struct {
	coders []Coder
	unpack []int64 // per coder
	sizes  []int64 // per file
	crcs   []uint32
}

// NewWriter returns a Writer of an archive to w.
func NewWriter(w io.Writer, opts ...WriterOption) *Writer {
	z := &Writer{w: w, cfg: writerConfig{method: LZMA2, level: DefaultLevel, delta: 1, solid: true,
		encodeHeader: true, encryptHeader: true, power: DefaultKeyDerivationPower, random: rand.Reader}}
	for _, o := range opts {
		o(&z.cfg)
	}
	c := &z.cfg
	if c.blockSize == 0 {
		c.blockSize = DefaultSolidBlockSize
	}
	z.err = c.check()
	if c.level == 0 {
		c.method = Copy
	}
	if c.filter == FilterAuto && c.method == Copy {
		c.filter = FilterNone
	}
	return z
}

func badOption(format string, args ...any) error {
	return core.HeaderError(formatName, format, args...)
}

// badSetting reports a writer option that cannot be used.
func badSetting(format string, args ...any) error {
	return fmt.Errorf("7z: "+format+": %w", append(args, fs.ErrInvalid)...)
}

func (c *writerConfig) check() error {
	switch {
	case c.encrypt && c.password == "":
		return fmt.Errorf("%w: WithEncryption with an empty password: %w", ErrHeader, fs.ErrInvalid)
	case c.level < 0 || c.level > 9:
		return badSetting("level %d is not between 0 and 9", c.level)
	case c.filter > FilterRISCV:
		return badSetting("unknown filter %d", c.filter)
	case c.delta < 1 || c.delta > 256:
		return badSetting("delta distance %d is not between 1 and 256", c.delta)
	case c.fileCount < 0:
		return badSetting("negative file count")
	case c.blockSize < 0:
		return badSetting("negative solid block size %d", c.blockSize)
	case c.dictionary != 0 && (c.dictionary < lzmacore.MinDictionarySize || c.dictionary > lzmacore.MaxDictionarySize):
		return badSetting("dictionary size %d is not between %d and %d", c.dictionary, lzmacore.MinDictionarySize, lzmacore.MaxDictionarySize)
	case c.dictionary != 0 && c.lzmaSet:
		return badSetting("WithDictionarySize and WithLZMA are both set; give lzma.WithDictionarySize")
	case c.ppmdOrder != 0 && (c.ppmdOrder < ppmd.MinOrder || c.ppmdOrder > ppmd.MaxOrderH):
		return badSetting("PPMd order %d is not between %d and %d", c.ppmdOrder, ppmd.MinOrder, ppmd.MaxOrderH)
	case c.ppmdMemory != 0 && (c.ppmdMemory < ppmd.MinMemoryH || c.ppmdMemory > ppmd.MaxMemory):
		return badSetting("PPMd memory %d is not between %d and %d", c.ppmdMemory, ppmd.MinMemoryH, uint32(ppmd.MaxMemory))
	case c.power < 0 || c.power > maxWritePower:
		return badSetting("key derivation power %d is not between 0 and %d", c.power, maxWritePower)
	}
	if c.lzmaSet || c.method == LZMA || c.method == LZMA2 {
		preset, opts := c.lzmaSettings()
		if _, err := lzma.ResolveSettings(preset, opts...); err != nil {
			return fmt.Errorf("7z: %w", err)
		}
	}
	switch c.method {
	case Copy, LZMA, LZMA2:
	case Deflate, Deflate64, BZip2:
	case PPMd:
		if _, err := ppmd.NewWriter(io.Discard, c.ppmdParams(-1)); err != nil {
			return badSetting("%w", err)
		}
	case Zstd:
	default:
		return core.Invalid(unsupported("", "writing "+c.method.String()))
	}
	return nil
}

// The dictionaries and LZMA presets of levels 1 to 9, as measured against
// 7-Zip's.
var (
	levelDictionary = [...]uint32{0, 256 << 10, 1 << 20, 4 << 20, 16 << 20, 32 << 20, 32 << 20, 64 << 20, 64 << 20, 64 << 20}
	levelPreset     = [...]int{0, 3, 3, 3, 4, 5, 6, 7, 8, 9}
	levelZstd       = [...]int{0, 1, 2, 3, 5, 7, 9, 12, 16, 19}
)

func (c *writerConfig) lzmaSettings() (int, []lzma.WriterOption) {
	if c.lzmaSet {
		return c.lzmaPreset, c.lzmaOptions[:len(c.lzmaOptions):len(c.lzmaOptions)]
	}
	level := max(c.level, 1)
	dict := levelDictionary[level]
	if c.dictionary != 0 {
		dict = c.dictionary
	}
	return levelPreset[level], []lzma.WriterOption{lzma.WithDictionarySize(dict)}
}

func (c *writerConfig) ppmdParams(size int64) ppmd.Params {
	p := ppmd.LevelParams(ppmd.VariantH, max(c.level, 1))
	if c.ppmdOrder != 0 {
		p.Order = c.ppmdOrder
	}
	if c.ppmdMemory != 0 {
		p.Memory = c.ppmdMemory
	} else if size >= 0 {
		p = p.ForSize(size)
	}
	return p
}

// Add writes an entry with data as its content; h.Size is not used. A
// directory takes none, and a symbolic link takes h.Linkname, not data.
func (w *Writer) Add(h *Header, data []byte) error {
	return w.AddContext(context.Background(), h, data)
}

// AddContext is Add, stopping with ctx's error when ctx is done. A cancelled
// entry leaves the Writer failed.
func (w *Writer) AddContext(ctx context.Context, h *Header, data []byte) (err error) {
	defer w.mark(&err)
	hh := *h
	hh.Size = int64(len(data))
	if hh.Type == TypeSymlink && len(data) == 0 {
		hh.Size = int64(len(hh.Linkname))
		data = []byte(hh.Linkname)
	} else if hh.Type == TypeSymlink {
		return fmt.Errorf("%w: a symbolic link's content is its Linkname", ErrContentSize)
	}
	return w.AddFromContext(ctx, &hh, bytes.NewReader(data))
}

// AddFrom writes an entry whose content is read from r, which must hold exactly
// h.Size bytes. A nil r is no content. A symbolic link takes h.Linkname and a
// nil r.
func (w *Writer) AddFrom(h *Header, r io.Reader) error {
	return w.AddFromContext(context.Background(), h, r)
}

// AddFromContext is AddFrom, stopping with ctx's error when ctx is done. A
// cancelled entry leaves the Writer failed.
func (w *Writer) AddFromContext(ctx context.Context, h *Header, r io.Reader) (err error) {
	defer w.mark(&err)
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.Type == TypeSymlink && r == nil {
		hh := *h
		hh.Size = int64(len(h.Linkname))
		h, r = &hh, strings.NewReader(h.Linkname)
	}
	ew, err := w.Create(h)
	if err != nil {
		return err
	}
	e := ew.(*entryWriter)
	if r != nil {
		buf := make([]byte, 1<<16)
		for {
			if err := ctx.Err(); err != nil {
				w.fail(err)
				return err
			}
			n, rerr := r.Read(buf)
			if _, err := e.Write(buf[:n]); err != nil {
				return err
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return w.fail(rerr)
			}
		}
	}
	return e.Close()
}

// Create starts an entry and returns the writer of its content, which takes
// exactly h.Size bytes. Starting the next entry, or closing the Writer, closes
// it. For a symbolic link the content is its target.
func (w *Writer) Create(h *Header) (_ io.WriteCloser, err error) {
	defer w.mark(&err)
	if w.closed {
		return nil, fs.ErrClosed
	}
	if w.err != nil {
		return nil, w.err
	}
	if w.open != nil {
		if err := w.open.Close(); err != nil {
			return nil, err
		}
	}
	f, err := makeFile(h)
	if err != nil {
		return nil, err
	}
	w.files = append(w.files, f)
	w.open = &entryWriter{w: w, size: f.h.Size}
	return w.open, nil
}

// makeFile checks a header and turns it into what is written.
func makeFile(h *Header) (wfile, error) {
	f := wfile{h: *h}
	name := h.Name
	if strings.HasSuffix(name, "/") {
		name = strings.TrimRight(name, "/")
		if f.h.Type == TypeFile {
			f.h.Type = TypeDir
		}
	}
	switch f.h.Type {
	case TypeFile, TypeSymlink:
	case TypeDir:
	default:
		return f, unsupported(h.Name, "entry type "+f.h.Type.String())
	}
	if len(h.RawName) != 0 && len(h.RawName)%2 == 0 && decodeName(h.RawName) == h.Name {
		f.name = h.RawName
		for i := 0; i < len(f.name); i += 2 {
			if f.name[i] == 0 && f.name[i+1] == 0 {
				return f, badOption("name with a zero character")
			}
		}
	} else {
		if name == "" || !utf8.ValidString(name) || strings.IndexByte(name, 0) >= 0 {
			return f, badOption("name %q is empty, not UTF-8 or has a zero byte", h.Name)
		}
		for _, u := range utf16.Encode([]rune(name)) {
			f.name = binary.LittleEndian.AppendUint16(f.name, u)
		}
	}
	if f.h.Size < 0 || f.h.Type == TypeDir && f.h.Size != 0 {
		return f, badOption("size %d of %s %q", f.h.Size, f.h.Type, h.Name)
	}
	for _, t := range [...]struct {
		from time.Time
		to   *uint64
		set  *bool
	}{{h.Created, &f.ctime, &f.birth}, {h.Accessed, &f.atime, &f.a}, {h.Modified, &f.mtime, &f.m}} {
		if t.from.IsZero() {
			continue
		}
		v, ok := toFiletime(t.from)
		if !ok {
			return f, badOption("time of %q before 1601 or too far ahead", h.Name)
		}
		*t.to, *t.set = v, true
	}
	if h.HasAttributes {
		f.attributes = h.Attributes
		if f.h.Type == TypeDir {
			f.attributes |= attrDirectory
		}
		return f, nil
	}
	f.attributes = attrArchive
	if f.h.Type == TypeDir {
		f.attributes = attrDirectory
	}
	mode, hasMode := h.UnixMode&0o7777, h.HasMode || h.UnixMode != 0
	if f.h.Type == TypeSymlink && !hasMode {
		mode, hasMode = 0o777, true
	}
	if hasMode {
		kind := uint32(modeRegular)
		switch f.h.Type {
		case TypeDir:
			kind = modeDir
		case TypeSymlink:
			kind = modeSymlink
		}
		f.attributes |= attrUnix | (kind|mode)<<16
	}
	return f, nil
}

func (w *Writer) fail(err error) error {
	if w.err == nil {
		w.err = err
	}
	return w.err
}

// entryWriter takes one entry's content.
type entryWriter struct {
	w      *Writer
	size   int64
	n      int64
	crc    uint32
	head   []byte // held until the folder is chosen
	chosen bool
	closed bool
}

// Write implements io.Writer.
func (e *entryWriter) Write(p []byte) (int, error) {
	w := e.w
	if e.closed {
		return 0, fs.ErrClosed
	}
	if w.err != nil {
		return 0, w.err
	}
	if int64(len(p)) > e.size-e.n {
		return 0, w.fail(fmt.Errorf("%w: more than %d bytes written", ErrContentSize, e.size))
	}
	n := len(p)
	e.n += int64(n)
	e.crc = crc32.Update(e.crc, crc32.IEEETable, p)
	if !e.chosen {
		k := min(n, headBytes-len(e.head))
		e.head = append(e.head, p[:k]...)
		p = p[k:]
		if len(e.head) < headBytes {
			return n, nil
		}
		if err := e.choose(); err != nil {
			return 0, w.fail(err)
		}
	}
	if _, err := w.folder.content.Write(p); err != nil {
		return 0, w.fail(err)
	}
	return n, nil
}

// choose picks the folder of the entry, starting a new one if the current one
// cannot take it.
func (e *entryWriter) choose() error {
	w := e.w
	c := &w.cfg
	f := c.filter
	if f == FilterAuto {
		f = detectFilter(e.head)
	}
	if d := w.folder; d != nil && (!c.solid || d.filter != f ||
		c.fileCount > 0 && len(d.rec.sizes) >= c.fileCount || e.size > c.blockSize-d.size) {
		if err := w.endFolder(); err != nil {
			return err
		}
	}
	if w.folder == nil {
		// The folder's size is known now if it will hold this file alone.
		known := int64(-1)
		if !c.solid || c.fileCount == 1 || e.size >= c.blockSize {
			known = e.size
		}
		if err := w.startFolder(f, known); err != nil {
			return err
		}
	}
	w.folder.size += e.size
	w.folder.rec.sizes = append(w.folder.rec.sizes, e.size)
	e.chosen = true
	_, err := w.folder.content.Write(e.head)
	e.head = nil
	return err
}

// Close ends the entry.
func (e *entryWriter) Close() error {
	w := e.w
	if e.closed {
		return w.err
	}
	e.closed = true
	w.open = nil
	if w.err != nil {
		return w.err
	}
	if e.n != e.size {
		return w.fail(fmt.Errorf("%w: %d bytes written of %d", ErrContentSize, e.n, e.size))
	}
	if e.size == 0 {
		w.files[len(w.files)-1].empty = true
		return nil
	}
	if !e.chosen {
		if err := e.choose(); err != nil {
			return w.fail(err)
		}
	}
	d := w.folder
	d.rec.crcs = append(d.rec.crcs, e.crc)
	return nil
}

// Close writes the header and ends the archive; it must be called. It does not
// close the underlying writer. An entry still open is closed first. Closing
// again returns the same result.
func (w *Writer) Close() error { return w.CloseContext(context.Background()) }

// CloseContext is Close, stopping with ctx's error when ctx is done.
func (w *Writer) CloseContext(ctx context.Context) error {
	if w.closed {
		return w.err
	}
	if w.err == nil && w.open != nil {
		w.open.Close()
	}
	w.closed = true
	if w.err == nil {
		w.err = ctx.Err()
	}
	if w.err == nil {
		w.err = w.finish()
	}
	w.folder, w.files = nil, nil
	return w.err
}

// output is the archive being written: the caller's seekable writer, or memory.
type output struct {
	ws    io.WriteSeeker
	start int64
	dst   io.Writer
	buf   bytes.Buffer
	max   int64
	pos   int64 // bytes after the signature header
}

func (o *output) Write(p []byte) (int, error) {
	if o.ws == nil {
		if int64(o.buf.Len())+int64(len(p)) > o.max {
			return 0, &LimitError{Format: formatName, Limit: "MaxBufferedSize", Max: o.max, Value: int64(o.buf.Len()) + int64(len(p))}
		}
		o.buf.Write(p)
		o.pos += int64(len(p))
		return len(p), nil
	}
	n, err := o.ws.Write(p)
	o.pos += int64(n)
	return n, err
}

// begin writes the place of the signature header.
func (w *Writer) begin() error {
	if w.out != nil {
		return nil
	}
	o := &output{dst: w.w, max: w.cfg.maxBuffered}
	switch {
	case o.max == 0:
		o.max = DefaultMaxBufferedSize
	case o.max < 0:
		o.max = math.MaxInt64
	}
	if ws, ok := w.w.(io.WriteSeeker); ok {
		if at, err := ws.Seek(0, io.SeekCurrent); err == nil {
			o.ws, o.start = ws, at
		}
	}
	w.out = o
	var blank [signatureSize]byte
	_, err := o.Write(blank[:])
	o.pos = 0
	return err
}

// patch writes the signature header over its place.
func (o *output) patch(offset, size int64, sum uint32) error {
	var h [signatureSize]byte
	copy(h[:], signature)
	h[6], h[7] = 0, 4
	le := binary.LittleEndian
	le.PutUint64(h[12:], uint64(offset))
	le.PutUint64(h[20:], uint64(size))
	le.PutUint32(h[28:], sum)
	le.PutUint32(h[8:], crc32.ChecksumIEEE(h[12:]))
	if o.ws == nil {
		b := o.buf.Bytes()
		copy(b, h[:])
		_, err := o.dst.Write(b)
		return err
	}
	end := o.start + signatureSize + o.pos
	if _, err := o.ws.Seek(o.start, io.SeekStart); err != nil {
		return err
	}
	if _, err := o.ws.Write(h[:]); err != nil {
		return err
	}
	at, err := o.ws.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if at != o.start+signatureSize {
		return errors.New("7z: the output does not write where it is positioned; it must not be opened for appending")
	}
	_, err = o.ws.Seek(end, io.SeekStart)
	return err
}

// finish ends the last folder and writes the header.
func (w *Writer) finish() error {
	if w.folder != nil {
		if err := w.endFolder(); err != nil {
			return err
		}
	}
	if err := w.begin(); err != nil {
		return err
	}
	if len(w.files) == 0 {
		return w.out.patch(0, 0, 0)
	}
	header := w.header()
	encrypt := w.cfg.password != "" && w.cfg.encryptHeader
	if w.cfg.encodeHeader || encrypt {
		var err error
		if header, err = w.encodeHeader(header, encrypt); err != nil {
			return err
		}
	}
	offset := w.out.pos
	if _, err := w.out.Write(header); err != nil {
		return err
	}
	return w.out.patch(offset, int64(len(header)), crc32.ChecksumIEEE(header))
}

// folderWriter is the folder being written: content goes through the filter,
// the compressor and the cipher to the output.
type folderWriter struct {
	filter  Filter
	size    int64 // declared content so far
	content io.Writer
	closers []func() error // from the content end
	packed  counter        // what reaches the output
	between counter        // what the compressor produces, before encryption
	rec     wfolder
}

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// held keeps the start of a folder's content until its size is known, or too
// large to matter, so that the compressor can be sized for it.
type held struct {
	open func(size int64) (io.WriteCloser, error) // size is -1 if not known
	w    io.WriteCloser
	buf  []byte
}

func (h *held) Write(p []byte) (int, error) {
	if h.w == nil {
		if len(h.buf)+len(p) <= holdBack {
			h.buf = append(h.buf, p...)
			return len(p), nil
		}
		if err := h.start(-1); err != nil {
			return 0, err
		}
	}
	return h.w.Write(p)
}

func (h *held) start(size int64) error {
	w, err := h.open(size)
	if err != nil {
		return err
	}
	h.w = w
	_, err = w.Write(h.buf)
	h.buf = nil
	return err
}

func (h *held) Close() error {
	if h.w == nil {
		if err := h.start(int64(len(h.buf))); err != nil {
			return err
		}
	}
	return h.w.Close()
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func (w *Writer) startFolder(f Filter, known int64) error {
	if err := w.begin(); err != nil {
		return err
	}
	d := &folderWriter{filter: f}
	w.folder = d
	d.packed.w = w.out
	sink := io.Writer(&d.packed)
	if w.cfg.password != "" {
		coder, enc, err := w.cipher(sink)
		if err != nil {
			return err
		}
		d.rec.coders = append(d.rec.coders, coder)
		sink = enc
		d.closers = append(d.closers, enc.finish)
	}
	d.between.w = sink

	method := len(d.rec.coders)
	d.rec.coders = append(d.rec.coders, Coder{Method: w.cfg.method, NumIn: 1, NumOut: 1})
	compressor := &held{open: func(size int64) (io.WriteCloser, error) {
		z, props, err := w.compressor(&d.between, size)
		d.rec.coders[method].Properties = props
		return z, err
	}}
	d.content = compressor
	d.closers = append([]func() error{compressor.Close}, d.closers...)
	if w.cfg.method == Copy {
		known = 0 // nothing to size
	}
	if known >= 0 {
		if err := compressor.start(known); err != nil {
			return err
		}
	}

	if f != FilterNone {
		c := Coder{NumIn: 1, NumOut: 1}
		var conv filter.Converter
		var err error
		if f == FilterDelta {
			c.Method, c.Properties = Delta, []byte{byte(w.cfg.delta - 1)}
			conv, err = filter.NewDeltaEncoder(w.cfg.delta)
		} else {
			c.Method = filterMethods[f].method
			conv, err = filter.NewEncoder(filterMethods[f].arch, 0)
		}
		if err != nil {
			return err
		}
		fw := filter.NewWriter(compressor, conv)
		d.rec.coders = append(d.rec.coders, c)
		d.content = fw
		d.closers = append([]func() error{fw.Close}, d.closers...)
	}
	return nil
}

// compressor returns the method's compressor over dst and the coder's
// properties, sized for size bytes of content if it is not negative.
func (w *Writer) compressor(dst io.Writer, size int64) (io.WriteCloser, []byte, error) {
	c := &w.cfg
	level := max(c.level, 1)
	switch c.method {
	case LZMA, LZMA2:
		preset, opts := c.lzmaSettings()
		s, err := lzma.ResolveSettings(preset, opts...)
		if err != nil {
			return nil, nil, err
		}
		dict := s.DictionarySize
		if size >= 0 && uint64(size) < uint64(dict) {
			// The smallest size of the form LZMA2 can name that holds it all.
			fit, err := lzma.DictionarySize(lzma.DictionaryProperty(max(uint32(size), 4096)))
			if err != nil {
				return nil, nil, err
			}
			dict = min(dict, fit)
			opts = append(opts, lzma.WithDictionarySize(dict))
		}
		if c.method == LZMA2 {
			z, err := lzma.NewLZMA2Writer(dst, preset, opts...)
			if err != nil {
				return nil, nil, err
			}
			return z, []byte{z.Property()}, nil
		}
		if size >= 0 {
			opts = append(opts, lzma.WithContentSize(size))
		}
		z, err := lzma.NewRawWriter(dst, preset, opts...)
		if err != nil {
			return nil, nil, err
		}
		b, err := lzmaProperties(z.Properties())
		return z, b, err
	case Deflate:
		// Levels below 4 compress noticeably worse than 7-Zip does.
		z, err := flate.NewWriter(dst, max(level, 4))
		if err != nil {
			return nil, nil, err
		}
		return z, nil, nil
	case Deflate64:
		z, err := deflate64.NewWriter(dst, level)
		if err != nil {
			return nil, nil, err
		}
		return z, nil, nil
	case BZip2:
		z, err := bzip2.NewWriter(dst, level)
		if err != nil {
			return nil, nil, err
		}
		return z, nil, nil
	case PPMd:
		p := c.ppmdParams(size)
		z, err := ppmd.NewWriter(dst, p, ppmd.WithEndMarker(false))
		if err != nil {
			return nil, nil, err
		}
		b, err := p.AppendProperties(nil)
		return z, b, err
	case Zstd:
		var opts []zstd.WriterOption
		if size >= 0 {
			opts = append(opts, zstd.WithSizeHint(size))
		}
		z, err := zstd.NewWriter(dst, levelZstd[level], opts...)
		if err != nil {
			return nil, nil, err
		}
		return z, nil, nil
	}
	return nopCloser{dst}, nil, nil
}

// lzmaProperties is the five-byte form: (pb*5+lp)*9+lc and the dictionary size.
func lzmaProperties(p lzma.Properties) ([]byte, error) {
	b := []byte{byte((p.PB*5+p.LP)*9 + p.LC)}
	return binary.LittleEndian.AppendUint32(b, p.DictionarySize), nil
}

// cipher returns an AES coder with a new initialisation vector and the
// encrypter writing to dst.
func (w *Writer) cipher(dst io.Writer) (Coder, *encrypter, error) {
	iv := make([]byte, 16)
	if _, err := io.ReadFull(w.cfg.random, iv); err != nil {
		return Coder{}, nil, fmt.Errorf("7z: reading an initialisation vector: %w", err)
	}
	if w.key == nil {
		key, err := deriveKey(context.Background(), utf16le(w.cfg.password), nil, w.cfg.power)
		if err != nil {
			return Coder{}, nil, err
		}
		w.key = key
	}
	enc, err := newEncrypter(dst, w.key, iv)
	// No salt; bit 6 and the low nibble of byte 1 make an IV of 16 bytes.
	props := append([]byte{0x40 | byte(w.cfg.power), 0x0F}, iv...)
	return Coder{Method: AES, NumIn: 1, NumOut: 1, Properties: props}, enc, err
}

func (w *Writer) endFolder() error {
	d := w.folder
	w.folder = nil
	for _, close := range d.closers {
		if err := close(); err != nil {
			return err
		}
	}
	// The cipher's output size is that of what it encrypted; every other coder
	// produces the content.
	for _, c := range d.rec.coders {
		n := d.size
		if c.Method == AES {
			n = d.between.n
		}
		d.rec.unpack = append(d.rec.unpack, n)
	}
	w.folders = append(w.folders, d.rec)
	w.packs = append(w.packs, d.packed.n)
	return nil
}

// mark makes the error of a call that leaves the Writer usable match ErrHeader.
func (w *Writer) mark(err *error) {
	if w.err == nil && !w.closed {
		*err = core.Refused(*err)
	}
}

// String returns the name of the value: "auto", "none", "Delta", "x86", "PowerPC", "IA-64", "ARM", "ARM-Thumb", "SPARC", "ARM64" or "RISC-V",
// or "unknown" for a value that is none of the constants.
func (f Filter) String() string {
	names := [...]string{"auto", "none", "Delta", "x86", "PowerPC", "IA-64", "ARM", "ARM-Thumb", "SPARC", "ARM64", "RISC-V"}
	if int(f) < len(names) {
		return names[f]
	}
	return "unknown"
}
