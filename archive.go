package onearchive

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"math"
	"strings"

	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/zip"
)

var errClosed = fmt.Errorf("onearchive: the Archive is closed: %w", fs.ErrClosed)

// Archive is an open archive. It is not safe for concurrent use.
type Archive struct {
	cfg    config
	format Format
	comp   *codec
	cont   *container // nil for a single compressed file
	closer io.Closer

	// The input: ra and size if it can be read at any offset, else stream.
	ra     io.ReaderAt
	size   int64
	stream io.Reader

	// report is the latest reader of a format that recovers. zip is the reader
	// of a zip's directory, which later passes under the same limits share, so
	// that damage met by one is not lost to the next.
	report    damageReporter
	zip       *zip.Reader
	zipLimits Limits

	// next is a reader already set up and not yet used.
	next   entryReader
	taken  bool // a stream has been handed to a reader
	closed bool

	// What the archive says about itself, once a reader has found it.
	comment string          // of a zip
	root    *cfb.Entry      // of a compound file
	volume  *iso9660.Volume // of an ISO 9660 image
}

// NewReader opens the archive held in the first size bytes of r. The format is
// found from the content, and for content that does not tell from the name
// given with WithFileName.
func NewReader(r io.ReaderAt, size int64, opts ...Option) (*Archive, error) {
	a := &Archive{ra: r, size: size, cfg: newConfig(opts)}
	if err := a.detect(context.Background()); err != nil {
		return nil, err
	}
	return a, nil
}

// OpenBytes opens an archive held in memory, which must not change while the
// Archive or anything read from it is in use.
func OpenBytes(b []byte, opts ...Option) (*Archive, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)), opts...)
}

// NewStreamReader opens the archive that r gives from its current position,
// reading forward only. Its entries can be iterated once, and each opened only
// while the iteration is on it. A zip is read through its local headers, which
// record neither permissions nor symbolic links; compound files, ISO 9660
// images, cabinets and 7z archives are held in memory, up to MaxTotalSize. In a
// cpio archive whose format stores the content of a hard-linked file once, the
// names that come before the content follow it here, as hard links, as they
// also do in a compressed cpio archive.
func NewStreamReader(r io.Reader, opts ...Option) (*Archive, error) {
	a := &Archive{stream: r, cfg: newConfig(opts)}
	if err := a.detect(context.Background()); err != nil {
		return nil, err
	}
	return a, nil
}

// Format returns the archive's format.
func (a *Archive) Format() Format { return a.format }

// Compression returns the compression around the whole archive.
func (a *Archive) Compression() Compression {
	if a.comp == nil {
		return NoCompression
	}
	return a.comp.id
}

// RandomAccess reports whether the entries can be opened at any time and in any
// order, and iterated more than once with each openable. Otherwise only the
// entry the iteration is on can be opened.
func (a *Archive) RandomAccess() bool {
	return a.ra != nil && a.comp == nil && a.format != FormatSingle
}

// Close releases the file that Open opened; the Archive cannot be iterated
// afterwards. It never closes a reader the caller passed in.
func (a *Archive) Close() error {
	a.next, a.closed = nil, true
	if a.closer == nil {
		return nil
	}
	c := a.closer
	a.closer = nil
	return c.Close()
}

// Entries iterates over the entries in archive order, duplicates included. An
// error ends the iteration and comes with a nil Entry. It starts from the
// beginning each time; an archive from NewStreamReader can be iterated once.
func (a *Archive) Entries() iter.Seq2[*Entry, error] {
	return a.EntriesContext(context.Background())
}

// EntriesContext is Entries, ending with ctx's error once ctx is done.
func (a *Archive) EntriesContext(ctx context.Context) iter.Seq2[*Entry, error] {
	return func(yield func(*Entry, error) bool) {
		r, err := a.pass(ctx, a.cfg)
		if err != nil {
			yield(nil, err)
			return
		}
		for i := 0; ; i++ {
			e, err := r.next(ctx)
			if err == io.EOF {
				return
			}
			if e != nil {
				e.from = a
				if a.ra != nil && a.comp != nil && a.cont != nil {
					a.reopenable(e, a.cfg, i)
				}
			}
			if !yield(e, err) || err != nil {
				return
			}
		}
	}
}

// pass returns a reader positioned before the first entry.
func (a *Archive) pass(ctx context.Context, cfg config) (entryReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.closed {
		return nil, errClosed
	}
	if r := a.next; r != nil {
		a.next = nil
		if cfg.limits == a.cfg.limits {
			return r, nil
		}
		if a.ra == nil {
			return r, nil // a stream is already being read under the limits it was opened with
		}
	}
	if a.ra == nil && a.taken {
		return nil, &UnsupportedError{Format: a.format.String(), Feature: "reading a stream a second time"}
	}
	return a.newPass(ctx, cfg)
}

// newPass sets up a reader of the archive from its start.
func (a *Archive) newPass(ctx context.Context, cfg config) (entryReader, error) {
	a.taken = true
	in := input{ra: a.ra, size: a.size, r: a.stream, cfg: &cfg}
	if a.comp != nil {
		z, info, err := a.decompress(in.stream(), &cfg)
		if err != nil {
			return nil, err
		}
		if a.cont == nil {
			return a.singleEntry(z, info, &cfg), nil
		}
		cfg.compressed = true
		in = input{r: z, cfg: &cfg}
	}
	return a.openContainer(ctx, in)
}

// openContainer opens the container and takes what it says about itself.
func (a *Archive) openContainer(ctx context.Context, in input) (entryReader, error) {
	if a.zip != nil && in.cfg.limits == a.zipLimits {
		in.zip = a.zip
	}
	r, err := a.cont.open(ctx, in)
	if d, ok := r.(damageReporter); err == nil && ok {
		a.report = d
	}
	if s, ok := r.(interface{ adopt(*Archive) }); err == nil && ok {
		s.adopt(a)
	}
	return r, err
}

// decompress opens the archive's codec on r. The size limits apply to what the
// archive holds, so the codec is given only the ratio.
func (a *Archive) decompress(r io.Reader, cfg *config) (io.Reader, fileInfo, error) {
	l := cfg.limits
	l.MaxTotalSize = Unlimited
	l.MaxExpansionRatio = core.Resolve(l.MaxExpansionRatio, core.DefaultMaxExpansionRatio)
	if l.MaxExpansionRatio == math.MaxInt64 {
		l.MaxExpansionRatio = Unlimited
	}
	return a.comp.open(r, l)
}

// recognised reports that the first bytes of a file say what it is.
func recognised(head []byte) bool { return codecFor(head) != nil || containerByContent(head) != nil }

// peekStream returns what detection looks at of r, and a reader that gives the
// whole of r again. It reads past peekSize only if those bytes show nothing.
// An error that comes after them is left for the reading of the archive, so
// that what is in front of damage can still be read.
func peekStream(r io.Reader) ([]byte, io.Reader, error) {
	b := bufio.NewReaderSize(r, max(deepPeek, 4096))
	h, err := b.Peek(peekSize)
	if err == nil && !recognised(h) {
		h, err = b.Peek(deepPeek)
	}
	h = bytes.Clone(h)
	switch {
	case err == nil || err == io.EOF:
		return h, b, nil
	case len(h) >= peekSize:
		// Everything buffered is in h.
		return h, io.MultiReader(bytes.NewReader(h), failed{err}), nil
	}
	return nil, nil, err
}

type failed struct{ err error }

func (f failed) Read([]byte) (int, error) { return 0, f.err }

// peekAt is peekStream for input that can be read at any offset.
func (a *Archive) peekAt() ([]byte, error) {
	var head []byte
	for _, n := range []int{peekSize, deepPeek} {
		if n = int(min(a.size, int64(n))); n == len(head) && head != nil || recognised(head) {
			break
		}
		head = make([]byte, n)
		if read, err := a.ra.ReadAt(head, 0); read < n {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	return head, nil
}

// detect finds the compression and the container, and sets up the first pass so
// that an archive that cannot be read is reported when it is opened.
func (a *Archive) detect(ctx context.Context) error {
	var first []byte
	if a.ra != nil {
		if a.size < 0 {
			return &FormatError{Format: "onearchive", Offset: -1, Expected: "a size of zero or more"}
		}
		var err error
		if first, err = a.peekAt(); err != nil {
			return err
		}
	} else {
		var err error
		if first, a.stream, err = peekStream(a.stream); err != nil {
			return err
		}
	}

	var err error
	name := a.cfg.fileName
	if err := a.findCompression(first, name); err != nil {
		return err
	}
	if a.comp == nil {
		if a.cont, err = a.findContainer(first, name, false); err != nil {
			return err
		}
		if a.cont == nil {
			if a.cfg.format == FormatSingle {
				return &FormatError{Format: "onearchive", Offset: 0, Expected: "a compressed file"}
			}
			return &FormatError{Format: "onearchive", Offset: 0, Expected: "a known archive or compression format"}
		}
		a.format = a.cont.format
		r, err := a.newPass(ctx, a.cfg)
		a.next = r
		return err
	}

	// Look inside the compression for a container.
	in := input{ra: a.ra, size: a.size, r: a.stream}
	cfg := a.cfg
	z, info, err := a.decompress(in.stream(), &cfg)
	if err != nil {
		return err
	}
	inner, z, err := peekStream(z)
	if err != nil {
		return err
	}
	if a.cont, err = a.findContainer(inner, name, true); err != nil {
		return err
	}
	if a.cont == nil {
		a.format = FormatSingle
		a.next, a.taken = a.singleEntry(z, info, &cfg), true
		return nil
	}
	a.format = a.cont.format
	cfg.compressed = true
	a.taken = true
	a.next, err = a.openContainer(ctx, input{r: z, cfg: &cfg})
	return err
}

// findCompression sets the compression: the one stated, else the one the first
// bytes show, else one that only the name can tell.
func (a *Archive) findCompression(first []byte, name string) error {
	if a.cfg.compSet {
		if a.cfg.comp != NoCompression {
			if a.comp = codecByID(a.cfg.comp); a.comp == nil {
				return core.Invalid(&UnsupportedError{Format: "onearchive", Feature: a.cfg.comp.String() + " compression"})
			}
		}
		return nil
	}
	if a.comp = codecFor(first); a.comp == nil && containerByContent(first) == nil {
		_, ext := splitName(name)
		if c := codecByExtension(ext); c != nil && c.match == nil {
			a.comp = c
		}
	}
	return nil
}

// findContainer picks the container of an archive: the one stated, else the one
// its first bytes or its name show. It is nil for a single file, and for data
// that is not known to be an archive.
func (a *Archive) findContainer(first []byte, name string, compressed bool) (*container, error) {
	switch f := a.cfg.format; f {
	case FormatUnknown:
	case FormatSingle:
		return nil, nil
	default:
		if c := containerOf(f); c != nil {
			return c, nil
		}
		return nil, core.Invalid(&UnsupportedError{Format: "onearchive", Feature: "a format that has no reader"})
	}
	if c := containerByContent(first); c != nil {
		return c, nil
	}
	return containerByName(first, name, compressed), nil
}

// extension returns the last extension of a name, with its dot.
func extension(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i:]
	}
	return ""
}
