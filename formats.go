package onearchive

import (
	"bytes"
	"context"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

// This file is where formats plug in: each container and each compression has a
// file of its own that registers it from init.

// Format is the kind of an archive.
type Format uint8

// The archive formats.
const (
	FormatUnknown Format = iota
	// FormatSingle is one compressed file, read as an archive of one entry.
	FormatSingle
	FormatTar
	FormatZip
	// FormatCFB is a compound file (MS-CFB): storages are directories and
	// streams are files.
	FormatCFB
	// FormatCpio is a cpio archive (newc, crc or odc).
	FormatCpio
	// FormatAr is a Unix ar archive.
	FormatAr
	// FormatISO is an ISO 9660 image.
	FormatISO
	// FormatCab is a Microsoft cabinet file.
	FormatCab
	// FormatRar is a RAR 5 archive; only stored entries can be read.
	FormatRar
	// FormatSevenZip is a 7z archive.
	FormatSevenZip
)

// String returns "single", "tar", "zip", "cfb", "cpio", "ar", "iso",
// "cab", "rar", "7z" or "unknown".
func (f Format) String() string {
	switch f {
	case FormatSingle:
		return "single"
	case FormatTar:
		return "tar"
	case FormatZip:
		return "zip"
	case FormatCFB:
		return "cfb"
	case FormatCpio:
		return "cpio"
	case FormatAr:
		return "ar"
	case FormatISO:
		return "iso"
	case FormatCab:
		return "cab"
	case FormatRar:
		return "rar"
	case FormatSevenZip:
		return "7z"
	}
	return "unknown"
}

// Compression is the compression around a whole archive or single file. The
// compression of entries inside a zip is not one.
type Compression uint8

// The compressions.
const (
	NoCompression Compression = iota
	Gzip
	LZ4
	Zstd
	BZip2
	// Brotli and LZMA data have no magic number: they are known by the file
	// name only.
	Brotli
	LZMA
	XZ
	Lzip
)

// String returns "none", "gzip", "lz4", "zstd", "bzip2", "brotli",
// "lzma", "xz" or "lzip".
func (c Compression) String() string {
	switch c {
	case Gzip:
		return "gzip"
	case LZ4:
		return "lz4"
	case Zstd:
		return "zstd"
	case BZip2:
		return "bzip2"
	case Brotli:
		return "brotli"
	case LZMA:
		return "lzma"
	case XZ:
		return "xz"
	case Lzip:
		return "lzip"
	}
	return "none"
}

// How sure a container's match is. A sure match wins over a likely one, and
// either over the file name.
const (
	noMatch = iota
	likelyMatch
	sureMatch
)

// container is how one archive format is recognised and read.
type container struct {
	format     Format
	extensions []string // lower case, with the dot
	peek       int      // bytes match wants to see
	// match judges the first bytes of the archive, fewer than peek if it is
	// shorter.
	match func(head []byte) int
	open  func(ctx context.Context, in input) (entryReader, error)

	// write lists the extensions Create takes for this format; create makes a
	// writer of it, nil if it cannot be written.
	write  []string
	create func(w io.Writer, c *createConfig) (entryWriter, error)
}

// input is what a container reads: ra and size when the archive can be read at
// any offset, else r.
type input struct {
	zip  *zip.Reader // of an earlier pass, to be used again
	ra   io.ReaderAt
	size int64
	r    io.Reader
	cfg  *config
}

// stream returns the archive from its start. A random-access input gives a new
// reader, which can seek, at each call.
func (in input) stream() io.Reader {
	if in.ra != nil {
		return io.NewSectionReader(in.ra, 0, in.size)
	}
	return in.r
}

// entryReader hands out the entries of one pass over an archive.
type entryReader interface {
	// next returns the next entry, or io.EOF after the last.
	next(ctx context.Context) (*Entry, error)
}

// codec is how one compression is recognised and undone.
type codec struct {
	id         Compression
	extensions []string // lower case, with the dot
	// match reports that the first bytes of a file are this compression's.
	match func(head []byte) bool
	// open returns the decompressed stream of r, and what the headers say
	// about the file. The stream's errors must be permanent.
	open func(r io.Reader, l Limits) (io.Reader, fileInfo, error)

	// compress returns a compressor to w at level, nil for the default, that
	// records what info says if it can; nil if it cannot be written.
	compress func(w io.Writer, level *int, info fileInfo) (io.WriteCloser, error)
}

// fileInfo is what a compressed file says about itself.
type fileInfo struct {
	name     string
	modified time.Time
}

// peekSize is what detection reads first: enough for all but a format that
// starts late.
const peekSize = 512

var (
	containers []*container
	codecs     []*codec
	// deepPeek is how much of an archive detection looks at when the first
	// peekSize bytes show nothing.
	deepPeek = peekSize
)

func registerContainer(c *container) {
	containers = append(containers, c)
	deepPeek = max(deepPeek, c.peek)
}

func registerCodec(c *codec) { codecs = append(codecs, c) }

// levelOr returns the level asked for, else def.
func levelOr(level *int, def int) int {
	if level != nil {
		return *level
	}
	return def
}

func codecByID(id Compression) *codec {
	for _, c := range codecs {
		if c.id == id {
			return c
		}
	}
	return nil
}

func codecByExtension(ext string) *codec {
	for _, c := range codecs {
		if slices.Contains(c.extensions, strings.ToLower(ext)) {
			return c
		}
	}
	return nil
}

func containerOf(f Format) *container {
	for _, c := range containers {
		if c.format == f {
			return c
		}
	}
	return nil
}

// hasMagic matches the files that start with magic.
func hasMagic(magic []byte) func([]byte) bool {
	return func(head []byte) bool { return bytes.HasPrefix(head, magic) }
}

func codecFor(head []byte) *codec {
	for _, c := range codecs {
		if c.match != nil && c.match(head) {
			return c
		}
	}
	return nil
}

// splitName takes the compression extension, if any, off the base name of an
// archive: "a.tar.gz" and "a.tgz" both give "a.tar" and ".gz".
func splitName(name string) (rest, compression string) {
	lower := strings.ToLower(name)
	for _, short := range []struct{ ext, compression string }{
		{".tgz", ".gz"}, {".tlz4", ".lz4"}, {".tzst", ".zst"}, {".tbz2", ".bz2"}, {".txz", ".xz"}, {".tlz", ".lz"}, {".tbz", ".bz2"},
	} {
		if strings.HasSuffix(lower, short.ext) {
			return name[:len(name)-len(short.ext)] + ".tar", short.compression
		}
	}
	for _, ext := range []string{".gz", ".lz4", ".zst", ".zstd", ".bz2", ".xz", ".lz", ".br", ".lzma"} {
		if strings.HasSuffix(lower, ext) {
			return name[:len(name)-len(ext)], ext
		}
	}
	return name, ""
}

// containerByContent picks the container that the first bytes of an archive
// match best, or nil.
func containerByContent(head []byte) *container {
	var best *container
	sure := noMatch
	for _, c := range containers {
		if m := c.match(head); m > sure {
			best, sure = c, m
		}
	}
	return best
}

// containerByName picks the container of an archive whose content does not
// tell, from its name without the compression extension.
func containerByName(head []byte, name string, compressed bool) *container {
	rest, _ := splitName(name)
	ext := strings.ToLower(extension(rest))
	if compressed {
		// Inside a compressed stream, a block of zeros is an empty tar, unless
		// the name says it is something else: disk images start with zeros too.
		if len(head) < 512 || bytes.Count(head[:512], []byte{0}) != 512 || name != "" && ext != ".tar" {
			return nil
		}
		ext = ".tar"
	}
	for _, c := range containers {
		if slices.Contains(c.extensions, ext) {
			return c
		}
	}
	return nil
}

// listed hands out entries that were all found on opening.
type listed []*Entry

func (l *listed) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(*l) == 0 {
		return nil, io.EOF
	}
	e := (*l)[0]
	*l = (*l)[1:]
	return e, nil
}

// drain reads the rest of a compressed stream, so that its checksum and length
// are checked.
func drain(ctx context.Context, r io.Reader) error {
	_, err := io.Copy(io.Discard, contextReader{ctx, r})
	return err
}

// hold reads a stream into memory, within MaxTotalSize, for a format that is
// read by offset. An input that can be read at any offset is left alone.
func hold(ctx context.Context, in *input, format string) error {
	if in.ra != nil {
		return nil
	}
	limit := totalLimit(in.cfg.limits)
	var b bytes.Buffer
	if _, err := b.ReadFrom(io.LimitReader(contextReader{ctx, in.r}, min(limit, math.MaxInt64-1)+1)); err != nil {
		return err
	}
	if int64(b.Len()) > limit {
		return &LimitError{Format: format, Limit: "MaxTotalSize", Max: limit, Value: int64(b.Len())}
	}
	in.ra, in.size = bytes.NewReader(b.Bytes()), int64(b.Len())
	return nil
}
