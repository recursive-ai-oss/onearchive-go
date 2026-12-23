package onearchive

import (
	"context"
	"io"
	"recursiveai.org/go/onearchive/internal/core"
)

// Copy writes e, an entry of an Archive, with everything its format records.
//
// When e comes from the format being written, the entry is written from the
// format's own header:
//
//   - zip: the compressed bytes are copied unchanged, with the method, comment,
//     extra fields, attributes and times. The archive's comment comes along
//     unless WithComment gives one. An entry that is encrypted stays so, under
//     its own password; one that is not is compressed again and encrypted if
//     the Writer has WithPassword. A zip read from a stream has no raw bytes to
//     copy: its entries are compressed again with their method, without the
//     comments and permissions that only the central directory holds, and an
//     encrypted one is refused unless the Writer has WithPassword.
//   - tar: owners, times and pax records, global ones included. A sparse file
//     is stored with its holes as zeros.
//   - cpio: inode numbers and link counts, so that the names of one file stay
//     one file. Copy all of them: Close fails if only names without the content
//     were copied.
//   - compound file: CLSIDs, state bits and times, those of the root storage
//     included. Names that [MS-CFB] forbids need cfb.WithLenientNames among
//     the WithCFBWriterOptions. A stream with state bits, which [MS-CFB] does not give streams,
//     is refused.
//   - 7z: creation and access times and attributes. The content is compressed
//     again with the Writer's method. An encrypted entry is refused unless the
//     Writer has WithPassword, which is then the one used.
//   - ISO 9660: the Rock Ridge fields and hard links, and the volume's
//     identifiers and dates unless WithISOWriterOptions gives some. The root
//     directory is not an entry, so its owner, permissions and times are not
//     copied, and the Rock Ridge creation, backup, expiration and effective
//     times are not written.
//   - ar: the member's header. Symbol tables are not entries and are not
//     copied, because they point into the old archive; run ranlib.
//
// Changes made to the fields of e since it was read are applied where the format
// can store them: Name, Linkname, Mode, the times and the owner. Type and Size
// describe the content and are not to be changed. Renaming a file does not
// change the links that point to it.
//
// Between different formats, and with WithNormalized, Copy does what AddFrom
// does with e and its content.
//
// The content is read as by e.Open, under the limits of the Archive, so for an
// archive read forward only e is copied while the iteration is on it. An entry
// that is refused leaves the Writer usable, as with Add.
func (w *Writer) Copy(e *Entry) error { return w.CopyContext(context.Background(), e) }

// CopyContext is Copy, failing with ctx's error once ctx is done.
func (w *Writer) CopyContext(ctx context.Context, e *Entry) error {
	switch {
	case w.err != nil:
		return w.err
	case w.closed:
		return errWriterClosed
	case ctx.Err() != nil:
		return w.fail(ctx.Err())
	}
	if c, ok := w.cw.(copier); ok && !w.cfg.normalize {
		if same, err := c.copy(ctx, e); same {
			if err != nil {
				return w.settle(ctx, err)
			}
			return nil
		}
	}
	if e.Type != TypeFile {
		return w.AddContext(ctx, e, nil)
	}
	if !w.cfg.normalize {
		src := source{open: func() (io.ReadCloser, error) { return e.OpenContext(ctx) }, size: -1}
		if e.Size > 0 {
			src.size = e.Size
		}
		return w.put(ctx, *e, src)
	}
	rc, err := e.OpenContext(ctx)
	if err != nil {
		return w.settle(ctx, reject(err))
	}
	defer rc.Close()
	return w.AddFromContext(ctx, e, rc)
}

// copier is an entryWriter that keeps what an entry of its own format records.
type copier interface {
	// copy writes e and reports true if it is of this writer's format, else
	// does nothing.
	copy(ctx context.Context, e *Entry) (bool, error)
}

// refusal marks an error met before anything of the entry was written, which
// leaves the Writer usable.
type refusal struct{ error }

func refused(err error) error {
	if err == nil {
		return nil
	}
	return refusal{err}
}

// reject is refused for an error that did not come from a format's Writer,
// which marks its own.
func reject(err error) error { return refused(core.Refused(err)) }

// settle returns the error of a failed entry, and fails the Writer unless the
// entry was only refused.
func (w *Writer) settle(ctx context.Context, err error) error {
	if r, ok := err.(refusal); ok && ctx.Err() == nil {
		return r.error
	}
	if r, ok := err.(refusal); ok {
		err = r.error
	}
	return w.fail(err)
}

// content opens the content of an entry that is about to be copied.
func content(ctx context.Context, e *Entry) (io.ReadCloser, error) {
	rc, err := e.OpenContext(ctx)
	return rc, reject(err)
}

// transfer writes size bytes of the content of e to the entry that create
// starts. The content is opened first, so that an entry that cannot be read
// leaves nothing behind.
func transfer(ctx context.Context, e *Entry, size int64, create func() (io.WriteCloser, error)) error {
	var r io.Reader
	if size > 0 {
		rc, err := content(ctx, e)
		if err != nil {
			return err
		}
		defer rc.Close()
		r = rc
	}
	w, err := create()
	if err != nil {
		return refused(err)
	}
	if r != nil {
		if err := copyContent(ctx, w, r, size); err != nil {
			return err
		}
	}
	return w.Close()
}
