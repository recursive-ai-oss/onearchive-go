package onearchive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/zip"
)

// Writer makes an archive or a compressed file. Entries are stored in the order
// they are added. An archive is written as entries are added; Close finishes it
// and must be called.
//
// The same entries and options give the same bytes: nothing is taken from the
// clock or the host but what AddPath and AddFS read from the files, which are
// their names, content, permissions and modification times.
//
// An entry that is refused before anything of it is written leaves the Writer
// usable: one the format cannot hold, or one whose content cannot be opened.
// A failed AddPath or AddFS does not, since it has added part of a tree.
// Any other failure leaves the Writer failed: every later call returns the same
// error, and a file being made by Create is removed. With WithNormalized,
// entries are written by Close, where every refusal is such a failure. A Writer
// is not safe for concurrent use.
type Writer struct {
	cfg    createConfig
	format Format
	codec  *codec // nil without compression
	level  *int   // the compression's

	out  io.Writer      // where the compressed bytes go
	z    io.WriteCloser // the compressor, nil without one
	cw   entryWriter    // the container, nil for a single compressed file
	file *atomicFile    // nil unless made by Create

	skip    []fs.FileInfo // the output itself, which AddPath and AddFS leave out
	pending []pending     // entries held back by WithNormalized
	added   int
	err     error
	closed  bool
}

// entryWriter writes the entries of one container format.
type entryWriter interface {
	// add writes one entry. r gives the content of a file, size bytes of it,
	// or to its end if size is -1.
	add(ctx context.Context, e *Entry, r io.Reader, size int64) error
	close(ctx context.Context) error
}

// source is the content of an entry that is to be written.
type source struct {
	open func() (io.ReadCloser, error) // nil for an entry without content
	size int64                         // -1 if unknown
}

type pending struct {
	e   Entry
	src source
}

var errWriterClosed = fmt.Errorf("onearchive: the Writer is closed: %w", fs.ErrClosed)

// CreateOption configures a Writer.
type CreateOption interface {
	applyCreate(*createConfig)
}

type createConfig struct {
	format    Format
	comp      Compression
	compSet   bool
	level     *int
	follow    bool
	normalize bool
	stamp     time.Time
	comment   string
	tar       tarWriterOptions
	zip       zipWriterOptions
	method    *zip.Method
	cpio      cpioWriterOptions
	ar        arWriterOptions
	cfb       cfbWriterOptions
	iso       isoWriterOptions
	sevenZip  sevenZipWriterOptions
	password  string
	// passwordSet tells a password given as "" from none.
	passwordSet bool
}

type createOption func(*createConfig)

func (f createOption) applyCreate(c *createConfig) { f(c) }

// WithLevel sets how hard to compress, on the scale of what compresses: the
// compression around the archive if there is one (gzip 0 to 12, bzip2 1 to 9,
// LZ4 up to 12, Zstandard 1 to 22 and the negative fast levels, Brotli 0 to
// 11, LZMA, xz and lzip 0 to 9), else the content of a 7z (0 to 9, 0 storing
// it), else the entries of a zip, whose level 0 stores
// them. Formats that compress nothing ignore it. Each has its own default.
func WithLevel(level int) CreateOption {
	return createOption(func(c *createConfig) { c.level = &level })
}

// WithFollowSymlinks makes AddPath and AddFS store what a symbolic link points
// to, wherever that is, in place of the link. A link that leads back to a
// directory holding it, or nowhere, is an error. By default links are stored as
// links.
func WithFollowSymlinks() CreateOption {
	return createOption(func(c *createConfig) { c.follow = true })
}

// WithNormalized makes the output depend on names, content and which files are
// executable only: entries are sorted by name, byte by byte; every
// modification time is t and other times are dropped; owners are cleared;
// permissions are 0755 for directories and executable files, 0777 for links
// and 0644 otherwise. A zero t stands for the earliest time the format stores,
// 1970 or for zip 1980.
//
// Because of the sorting, nothing is written before Close: files added by
// AddPath and AddFS are read then, and content given to Add and AddFrom is held
// in memory.
func WithNormalized(t time.Time) CreateOption {
	return createOption(func(c *createConfig) { c.normalize, c.stamp = true, t })
}

// WithComment sets the comment of a zip archive. Other formats have none and
// refuse it.
func WithComment(comment string) CreateOption {
	return createOption(func(c *createConfig) { c.comment = comment })
}

// NewWriter returns a Writer to w, which it never closes. It makes an
// uncompressed tar unless WithFormat and WithCompression say otherwise.
func NewWriter(w io.Writer, opts ...CreateOption) (*Writer, error) {
	z := &Writer{out: w}
	for _, o := range opts {
		o.applyCreate(&z.cfg)
	}
	z.format = z.cfg.format
	if z.format == FormatUnknown {
		z.format = FormatTar
	}
	if s, ok := w.(interface{ Stat() (fs.FileInfo, error) }); ok {
		if info, err := s.Stat(); err == nil {
			z.skip = append(z.skip, info)
		}
	}
	if err := z.start(z.cfg.comp); err != nil {
		return nil, err
	}
	return z, nil
}

// choose finds the format and compression of a file to be created: the options,
// else what the name's extensions say.
func choose(cfg *createConfig, name string) (Format, Compression, error) {
	rest, ext := splitName(filepath.Base(name))
	comp := cfg.comp
	if !cfg.compSet && ext != "" {
		c := codecByExtension(ext)
		if c == nil {
			return 0, 0, unwritable(ext + " compression")
		}
		comp = c.id
	}
	format := cfg.format
	if format == FormatUnknown {
		last := strings.ToLower(extension(rest))
		for _, c := range containers {
			if slices.Contains(c.write, last) {
				format = c.format
			}
		}
	}
	if format == FormatUnknown {
		// A compressed file, unless the extension is that of an archive that
		// cannot be written from its name.
		if cfg.compSet || ext == "" ||
			containerByName(nil, rest, false) != nil {
			return 0, 0, unwritable("an archive named " + filepath.Base(name) + " without WithFormat")
		}
		format = FormatSingle
	}
	return format, comp, nil
}

func unwritable(what string) error {
	return &UnsupportedError{Format: "onearchive", Feature: "writing " + what}
}

// start sets up the compression and the container.
func (w *Writer) start(comp Compression) error {
	if comp != NoCompression {
		if w.codec = codecByID(comp); w.codec == nil || w.codec.compress == nil {
			return core.Invalid(unwritable(comp.String() + " compression"))
		}
		w.level = w.cfg.level
	}
	if w.cfg.comment != "" && w.format != FormatZip {
		return core.Invalid(unwritable("a comment in " + w.format.String() + " archives"))
	}
	if w.cfg.passwordSet && w.cfg.password == "" {
		return fmt.Errorf("onearchive: an empty password would encrypt nothing: %w", fs.ErrInvalid)
	}
	if w.cfg.password != "" && w.format != FormatZip && w.format != FormatSevenZip {
		return core.Invalid(unwritable("a password on " + w.format.String() + " archives"))
	}
	if w.format == FormatSingle {
		if w.codec == nil {
			return core.Invalid(unwritable("a single file without compression"))
		}
		// Bad levels are reported now, not at the first entry.
		_, err := w.codec.compress(io.Discard, w.level, fileInfo{})
		return err
	}
	cont := containerOf(w.format)
	if cont == nil || cont.create == nil {
		return core.Invalid(unwritable(w.format.String() + " archives"))
	}
	out := w.out
	if w.codec != nil {
		if w.format == FormatCFB {
			return core.Invalid(unwritable("a compressed compound file, which could not be read"))
		}
		var err error
		if w.z, err = w.codec.compress(out, w.level, fileInfo{}); err != nil {
			return err
		}
		out = w.z
	}
	cfg := w.cfg
	if w.codec != nil {
		cfg.level = nil // it was the compression's
	}
	var err error
	w.cw, err = cont.create(out, &cfg)
	return err
}

// Format returns the format being written.
func (w *Writer) Format() Format { return w.format }

// Compression returns the compression around the whole archive.
func (w *Writer) Compression() Compression {
	if w.codec == nil {
		return NoCompression
	}
	return w.codec.id
}

// Add adds the entry e with the content data, which is what a file holds; other
// entries take none. Of e it uses Name, Type, Linkname, Mode, Modified,
// Accessed, Changed, the owner and the device numbers, as far as the format records
// them; e.Size and the unexported state of an Entry that was read are ignored.
// A Mode without permission bits gives 0644, or 0755 for a directory, unless
// HasMode says the bits are stored ones; a zero Modified gives 1970, or for zip
// 1980.
//
// Names are stored as given, with '/' between components: what extracts them
// judges them.
//
// For an entry read from an archive, Add and AddFrom therefore drop what only
// its format records, such as pax records, zip comments, extra fields and
// methods, compound file CLSIDs, hard links of cpio and 7z attributes. Copy
// keeps them.
func (w *Writer) Add(e *Entry, data []byte) error {
	return w.AddContext(context.Background(), e, data)
}

// AddContext is Add, failing with ctx's error once ctx is done.
func (w *Writer) AddContext(ctx context.Context, e *Entry, data []byte) error {
	src := source{size: -1}
	if e.Type == TypeFile {
		if w.cfg.normalize {
			data = bytes.Clone(data)
		}
		src = memory(data)
	}
	return w.put(ctx, *e, src)
}

func memory(data []byte) source {
	return source{open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		size: int64(len(data))}
}

// AddFrom is Add for content read from r. An e.Size above zero is the length r
// must give, no more and no less; else r is read to its end, and held in memory
// if the format needs the length first (tar, cpio, ar). See Add for what is
// taken from e, and Copy to keep everything an entry of an archive records.
func (w *Writer) AddFrom(e *Entry, r io.Reader) error {
	return w.AddFromContext(context.Background(), e, r)
}

// AddFromContext is AddFrom, failing with ctx's error once ctx is done.
func (w *Writer) AddFromContext(ctx context.Context, e *Entry, r io.Reader) error {
	src := source{size: -1}
	if e.Type == TypeFile {
		src.open = func() (io.ReadCloser, error) { return io.NopCloser(r), nil }
		if e.Size > 0 {
			src.size = e.Size
		}
		if w.cfg.normalize && w.err == nil && !w.closed {
			var b bytes.Buffer
			if err := copyContent(ctx, &b, r, src.size); err != nil {
				return w.fail(err)
			}
			src = memory(b.Bytes())
		}
	}
	return w.put(ctx, *e, src)
}

// put writes an entry, or holds it back to be sorted.
func (w *Writer) put(ctx context.Context, e Entry, src source) error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return errWriterClosed
	}
	if err := ctx.Err(); err != nil {
		return w.fail(err)
	}
	if !w.cfg.normalize {
		if err := w.write(ctx, &e, src); err != nil {
			return w.settle(ctx, err)
		}
		return nil
	}
	perm := fs.FileMode(0o644)
	switch {
	case e.Type == TypeDir || e.Type == TypeFile && e.Mode&0o111 != 0:
		perm = 0o755
	case e.Type == TypeSymlink:
		perm = 0o777
	}
	e.Mode, e.HasMode = e.Mode.Type()|perm, true
	e.Modified, e.Accessed, e.Changed = w.cfg.stamp, time.Time{}, time.Time{}
	e.UID, e.GID, e.Uname, e.Gname = 0, 0, "", ""
	w.pending = append(w.pending, pending{e, src})
	return nil
}

func (w *Writer) write(ctx context.Context, e *Entry, src source) error {
	var r io.Reader = bytes.NewReader(nil)
	size := int64(0)
	if src.open != nil {
		rc, err := src.open()
		if err != nil {
			return reject(err)
		}
		defer rc.Close()
		r, size = contextReader{ctx, rc}, src.size
	}
	if w.cw != nil {
		return w.cw.add(ctx, e, r, size)
	}
	// A compressed file that is not an archive holds one file.
	if e.Type != TypeFile || w.added > 0 {
		return reject(unwritable("anything but one file without an archive format"))
	}
	z, err := w.codec.compress(w.out, w.level, fileInfo{name: e.Name, modified: e.Modified})
	if err != nil {
		return reject(err)
	}
	w.added++
	w.z = z
	return copyContent(ctx, z, r, size)
}

var errLength = errors.New("onearchive: the content is not of the declared length")

// copyContent copies size bytes of r, which must end there; all of r if size is
// -1.
func copyContent(ctx context.Context, dst io.Writer, r io.Reader, size int64) error {
	r = contextReader{ctx, r}
	if size < 0 {
		_, err := io.Copy(dst, r)
		return err
	}
	if _, err := io.CopyN(dst, r, size); err != nil {
		if err == io.EOF {
			return errLength
		}
		return err
	}
	var more [1]byte
	switch _, err := io.ReadFull(r, more[:]); err {
	case io.EOF:
		return nil
	case nil:
		return errLength
	default:
		return err
	}
}

// sized returns the content and its length, reading it into memory if the
// length is not known.
func sized(r io.Reader, size int64) (io.Reader, int64, error) {
	if size >= 0 {
		return r, size, nil
	}
	var b bytes.Buffer
	if _, err := b.ReadFrom(r); err != nil {
		return nil, 0, err
	}
	return &b, int64(b.Len()), nil
}

// fail makes the Writer unusable and removes the file it was making.
func (w *Writer) fail(err error) error {
	w.err = err
	w.pending = nil
	if w.file != nil {
		w.file.remove()
	}
	return err
}

// Close finishes the output, and for a Writer from Create puts the file in
// place. After a failed call it returns that call's error; a second Close
// returns an error matching fs.ErrClosed. It does not close the writer given to
// NewWriter.
func (w *Writer) Close() error { return w.CloseContext(context.Background()) }

// CloseContext is Close, failing with ctx's error if ctx is done before the
// output is complete.
func (w *Writer) CloseContext(ctx context.Context) error {
	switch {
	case w.err != nil:
		w.closed = true
		return w.err
	case w.closed:
		return errWriterClosed
	}
	w.closed = true
	if err := w.finish(ctx); err != nil {
		return w.fail(err)
	}
	return nil
}

func (w *Writer) finish(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slices.SortStableFunc(w.pending, func(a, b pending) int { return strings.Compare(a.e.Name, b.e.Name) })
	for i := range w.pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.write(ctx, &w.pending[i].e, w.pending[i].src); err != nil {
			if r, ok := err.(refusal); ok {
				err = r.error
			}
			return err
		}
		w.pending[i] = pending{}
	}
	if w.cw != nil {
		if err := w.cw.close(ctx); err != nil {
			return err
		}
	} else if w.added == 0 {
		return unwritable("a compressed file with nothing in it")
	}
	if w.z != nil {
		if err := w.z.Close(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.file != nil {
		return w.file.commit()
	}
	return nil
}

// Discard gives up on an unfinished output: a file being made by Create is
// removed and whatever was at its path stays. After Close it does nothing, so
// it can be deferred.
func (w *Writer) Discard() error {
	if w.closed {
		return nil
	}
	w.closed = true
	w.pending = nil
	if w.err != nil || w.file == nil {
		return nil
	}
	return w.file.remove()
}
