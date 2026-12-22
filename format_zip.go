package onearchive

import (
	"context"
	"io"
	"io/fs"
	"strings"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/zip"
)

func init() {
	registerContainer(&container{
		format: FormatZip, extensions: []string{".zip"}, peek: 4,
		match: func(head []byte) int {
			if len(head) >= 4 {
				switch string(head[:4]) {
				case "PK\x03\x04", "PK\x05\x06", "PK\x07\x08", "PK00":
					return sureMatch
				}
			}
			return noMatch
		},
		open: openZip,
	})
}

func openZip(ctx context.Context, in input) (entryReader, error) {
	opts := []zip.ReaderOption{zip.WithLimits(in.cfg.limits)}
	if in.cfg.recovery {
		opts = append(opts, zip.WithRecovery())
	}
	if in.ra == nil {
		return &zipStream{r: zip.NewStreamReader(in.r, opts...), limits: in.cfg.limits}, nil
	}
	r, err := zip.NewReaderContext(ctx, in.ra, in.size, opts...)
	if err != nil {
		return nil, err
	}
	z := &zipEntries{limits: in.cfg.limits}
	// What recovery found damaged on opening, by the offset of the local header.
	damaged := map[int64]bool{}
	for _, d := range r.Damage() {
		if d.Name != "" {
			damaged[d.Offset] = true
		}
	}
	for e, err := range r.Entries() {
		if err != nil {
			return nil, err
		}
		z.rest = append(z.rest, e)
		z.damaged = append(z.damaged, damaged[e.Offset])
	}
	return z, nil
}

// zipEntries reads a zip through its central directory.
type zipEntries struct {
	limits  Limits
	rest    []*zip.Entry
	damaged []bool // as rest
}

func (z *zipEntries) next(ctx context.Context) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(z.rest) == 0 {
		return nil, io.EOF
	}
	h := z.rest[0]
	z.rest = z.rest[1:]
	e := zipEntry(&h.Header)
	e.Damaged, z.damaged = z.damaged[0], z.damaged[1:]
	e.open, e.sys = h.OpenContext, h
	if e.Type == TypeSymlink {
		// The target is the entry's content.
		if err := core.CheckNameLength(z.limits, "zip", int(min(h.Size, 1<<30))); err != nil {
			return nil, err
		}
		target, err := h.AppendContext(ctx, nil)
		if err != nil {
			return nil, err
		}
		e.Linkname, e.Size = string(target), 0
	}
	return e, nil
}

func zipEntry(h *zip.Header) *Entry {
	mode := h.Mode()
	host := h.CreatorVersion >> 8
	e := &Entry{
		Name: h.Name, Size: h.Size, Mode: mode, Modified: h.Modified, Accessed: h.Accessed,
		// Only Unix and OS X hosts (APPNOTE 4.4.2) record permissions.
		HasMode: (host == 3 || host == 19) && h.ExternalAttrs>>16 != 0,
	}
	switch {
	case mode.IsDir():
		e.Type = TypeDir
		e.Size = 0
		if n := strings.TrimRight(e.Name, `/\`); n != "" {
			e.Name = n
		}
	case mode&fs.ModeSymlink != 0:
		e.Type = TypeSymlink
	case mode&fs.ModeCharDevice != 0:
		e.Type = TypeCharDevice
	case mode&fs.ModeDevice != 0:
		e.Type = TypeBlockDevice
	case mode&fs.ModeNamedPipe != 0:
		e.Type = TypeFifo
	case mode&fs.ModeSocket != 0:
		e.Type = TypeSocket
	}
	return e
}

// zipStream reads a zip forward through its local headers, which record neither
// permissions nor links.
type zipStream struct {
	r      *zip.StreamReader
	limits Limits
	n      int // entries returned
}

func (z *zipStream) next(ctx context.Context) (*Entry, error) {
	h, err := z.r.NextContext(ctx)
	if err != nil {
		return nil, err
	}
	z.n++
	e := zipEntry(h)
	if h.Flags&zip.FlagDataDescriptor != 0 {
		e.Size = -1
	}
	n, opened := z.n, false
	e.sys = h
	e.open = func(ctx context.Context) (io.ReadCloser, error) {
		if z.n != n || opened {
			return nil, streamedPast("zip", e.Name)
		}
		opened = true
		return io.NopCloser(contextReader{ctx, z.r}), nil
	}
	return e, nil
}
