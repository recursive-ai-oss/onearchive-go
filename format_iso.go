package onearchive

import (
	"context"
	"io"
	"strings"

	"recursiveai.org/go/onearchive/iso9660"
)

// isoMagicEnd is where the identifier of the first volume descriptor ends, after
// 16 sectors of system area (ECMA-119 6.2.1, 8.1.2).
const isoMagicEnd = 16*2048 + 6

func init() {
	registerContainer(&container{
		format: FormatISO, extensions: []string{".iso"}, peek: isoMagicEnd,
		// The system area is free for anything, so another format's magic at the
		// start wins.
		match: func(head []byte) int {
			if len(head) >= isoMagicEnd && string(head[isoMagicEnd-5:isoMagicEnd]) == "CD001" {
				return likelyMatch
			}
			return noMatch
		},
		open:  openISO,
		write: []string{".iso"}, create: createISO,
	})
}

type (
	isoReaderOptions []iso9660.ReaderOption
	isoWriterOptions []iso9660.WriterOption
)

// WithISOReaderOptions passes options to the ISO 9660 reader, after those made
// from this package's. They take effect at opening.
func WithISOReaderOptions(opts ...iso9660.ReaderOption) Option {
	return readOption(func(c *config) { c.iso = append(c.iso, opts...) })
}

// WithISOWriterOptions passes options to the ISO 9660 writer, such as
// iso9660.WithVolume. Other formats ignore them.
func WithISOWriterOptions(opts ...iso9660.WriterOption) CreateOption {
	return createOption(func(c *createConfig) { c.iso = append(c.iso, opts...) })
}

func openISO(ctx context.Context, in input) (entryReader, error) {
	if err := hold(ctx, &in, "iso9660"); err != nil {
		return nil, err
	}
	opts := append([]iso9660.ReaderOption{iso9660.WithLimits(in.cfg.limits)}, in.cfg.iso...)
	r, err := iso9660.NewReaderContext(ctx, in.ra, in.size, opts...)
	if err != nil {
		return nil, err
	}
	volume := r.Volume()
	list := volumeList{volume: &volume}
	for h, err := range r.Entries() {
		if err != nil {
			return nil, err
		}
		list.listed = append(list.listed, isoEntry(h))
	}
	return &list, nil
}

// volumeList is the entries of an image and what it says about itself.
type volumeList struct {
	listed
	volume *iso9660.Volume
}

func (v *volumeList) adopt(a *Archive) { a.volume = v.volume }

func isoEntry(h *iso9660.Entry) *Entry {
	e := &Entry{
		Name: h.Name, Linkname: h.Linkname, Size: h.Size, Mode: h.FileMode(),
		// Without Rock Ridge no permissions are stored.
		HasMode:  h.UnixMode != 0 && h.UnixMode != iso9660.NoPermissions,
		Modified: h.Modified, Accessed: h.Accessed, Changed: h.Changed,
		UID: h.UID, GID: h.GID, DevMajor: h.DevMajor, DevMinor: h.DevMinor,
		open: h.OpenContext, sys: h,
	}
	switch h.Type {
	case iso9660.TypeDir:
		e.Type = TypeDir
		e.Name = strings.TrimRight(e.Name, "/")
	case iso9660.TypeSymlink:
		e.Type = TypeSymlink
	case iso9660.TypeChar:
		e.Type = TypeCharDevice
	case iso9660.TypeBlock:
		e.Type = TypeBlockDevice
	case iso9660.TypeFifo:
		e.Type = TypeFifo
	case iso9660.TypeSocket:
		e.Type = TypeSocket
	}
	if !e.HasMode {
		e.Mode = placeholderMode(e.Mode)
	}
	return e
}

func createISO(w io.Writer, c *createConfig) (entryWriter, error) {
	return &isoWriter{w: iso9660.NewWriter(w, c.iso...)}, nil
}

// isoWriter holds the content until the image is written, when closed.
type isoWriter struct {
	w         *iso9660.Writer
	volumeSet bool
	links     map[isoFile]string // the first name copied of a hard-linked file
}

// isoFile is a file of an image that has several names.
type isoFile struct {
	from                 *Archive
	serial, extent, size int64
}

var isoTypes = map[EntryType]iso9660.Type{
	TypeFile: iso9660.TypeReg, TypeDir: iso9660.TypeDir, TypeSymlink: iso9660.TypeSymlink,
	TypeHardlink: iso9660.TypeLink, TypeCharDevice: iso9660.TypeChar, TypeBlockDevice: iso9660.TypeBlock,
	TypeFifo: iso9660.TypeFifo, TypeSocket: iso9660.TypeSocket,
}

func (i *isoWriter) add(ctx context.Context, e *Entry, r io.Reader, size int64) error {
	typ, ok := isoTypes[e.Type]
	if !ok {
		return refused(unwritable("a " + e.Type.String() + " in an image"))
	}
	h := &iso9660.Header{
		Name: strings.TrimRight(e.Name, "/"), Linkname: e.Linkname, Type: typ,
		UnixMode: unixMode(e, iso9660.NoPermissions), UID: e.UID, GID: e.GID,
		Modified: e.Modified, Accessed: e.Accessed, Changed: e.Changed, DevMajor: e.DevMajor, DevMinor: e.DevMinor,
	}
	if e.Type == TypeFile {
		var err error
		if r, h.Size, err = sized(r, size); err != nil {
			return err
		}
	}
	w, err := i.w.Create(h)
	if err != nil {
		return refused(err)
	}
	if e.Type == TypeFile {
		if err := copyContent(ctx, w, r, h.Size); err != nil {
			return err
		}
	}
	return w.Close()
}

func (i *isoWriter) close(ctx context.Context) error { return i.w.CloseContext(ctx) }
