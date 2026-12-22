package onearchive

import (
	"context"
	"errors"
	"io"
	"io/fs"
)

// OpenName returns the content of the entry with the given Name, compared byte
// for byte. Where a name is repeated it is the first in archive order; extraction
// of a tar keeps the last, so use Entries to choose. A name no entry has gives
// an error matching fs.ErrNotExist. As with Entry.Open, directories and links
// have no content of their own: a hard link's is that of the entry Linkname
// names.
//
// Each call reads the entries from the start, and for a compressed archive
// decompresses everything before the entry, so use Entries to read many. An
// archive from NewStreamReader can be searched once. The caller closes the
// result.
func (a *Archive) OpenName(name string) (io.ReadCloser, error) {
	return a.OpenNameContext(context.Background(), name)
}

// OpenNameContext is OpenName, failing with ctx's error once ctx is done, the
// reading of the result included.
func (a *Archive) OpenNameContext(ctx context.Context, name string) (io.ReadCloser, error) {
	for e, err := range a.EntriesContext(ctx) {
		if err != nil {
			return nil, err
		}
		if e.Name == name {
			return e.OpenContext(ctx)
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// Comment returns the comment of a zip that can be read at any offset. Other
// archives have none, and a zip read from a stream does not show it: it is at
// the end of the file. It is as stored, which Writer.Copy carries over; give it
// to WithComment to keep it in a zip that nothing is copied into.
func (a *Archive) Comment() string { return a.comment }

// reopenable makes e, the i-th entry of a compressed archive whose input can be
// read again, openable after the iteration has left it: the archive is then
// decompressed anew, under the same limits, up to the entry.
func (a *Archive) reopenable(e *Entry, cfg config, i int) {
	open := e.open
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		rc, err := open(ctx)
		// The format's reader refuses an entry it has passed or given already.
		if err == nil || !errors.Is(err, ErrUnsupported) {
			return rc, err
		}
		if a.closed {
			return nil, errClosed
		}
		// What Damage reports stays that of the iteration, not of this reading
		// up to one entry.
		report := a.report
		r, err2 := a.newPass(ctx, cfg)
		a.report = report
		if err2 != nil {
			return nil, err2
		}
		var again *Entry
		for range i + 1 {
			if again, err2 = r.next(ctx); err2 == io.EOF {
				// The input is not what it was.
				return nil, &FormatError{Format: a.format.String(), Entry: e.Name, Offset: -1,
					Expected: "the entries read before", Err: io.ErrUnexpectedEOF}
			} else if err2 != nil {
				return nil, err2
			}
		}
		if again.Name != e.Name || again.Size != e.Size {
			return nil, &FormatError{Format: a.format.String(), Entry: e.Name, Offset: -1, Expected: "the entries read before"}
		}
		return again.open(ctx)
	}
}
