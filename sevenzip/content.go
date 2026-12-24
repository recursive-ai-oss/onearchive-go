package sevenzip

import (
	"context"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

const maxIdle = 2

// decoder is the running decoding of one folder.
type decoder struct {
	folder int
	out    io.Reader // the folder's content
	off    int64     // how far it has been read
	pipe   *pipeline
}

// failure is where a folder's content stopped decoding, and why. Content from
// there on fails at once: decoding the folder again for every entry after the
// damage would cost the folder's size each time.
type failure struct {
	at  int64
	err error
}

// damaged returns the folder's failure for an entry that starts at or after it.
func (r *Reader) damaged(e *Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.broken[e.Folder]; ok && e.FolderOffset >= f.at {
		return renamed(f.err, e.Name)
	}
	return nil
}

func (r *Reader) record(folder int, at int64, err error) {
	if !errors.Is(err, ErrFormat) && !errors.Is(err, ErrChecksum) && !errors.Is(err, ErrLimit) &&
		!errors.Is(err, ErrPassword) && !errors.Is(err, ErrUnsupported) {
		return // the source failed, not the content
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.broken[folder]; ok && f.at <= at {
		return
	}
	if r.broken == nil {
		r.broken = map[int]failure{}
	}
	r.broken[folder] = failure{at, err}
}

// renamed is err as an error of the named entry.
func renamed(err error, entry string) error {
	switch err := err.(type) {
	case *FormatError:
		c := *err
		c.Entry = entry
		return &c
	case *ChecksumError:
		c := *err
		c.Entry = entry
		return &c
	case *PasswordError:
		c := *err
		c.Entry = entry
		return &c
	case *LimitError:
		c := *err
		c.Entry = entry
		return &c
	}
	return err
}

// take returns a decoder of the folder that has not passed offset at.
func (r *Reader) take(ctx context.Context, folder int, at int64, entry string) (*decoder, error) {
	r.mu.Lock()
	best := -1
	for i, d := range r.idle {
		if d.folder == folder && d.off <= at && (best < 0 || d.off > r.idle[best].off) {
			best = i
		}
	}
	if best >= 0 {
		d := r.idle[best]
		r.idle = slices.Delete(r.idle, best, best+1)
		r.mu.Unlock()
		d.pipe.entry = entry
		return d, nil
	}
	r.mu.Unlock()
	f := &r.main.folders[folder]
	first := f.FirstPackStream
	n := len(f.PackedStreams)
	d, err := r.newDecoder(ctx, f, r.packOffsets[first:first+n], r.main.packSizes[first:first+n], entry)
	if err != nil {
		return nil, err
	}
	d.folder = folder
	return d, nil
}

func (r *Reader) put(d *decoder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.idle) >= maxIdle {
		r.idle[0].pipe.close()
		r.idle = slices.Delete(r.idle, 0, 1) // drop the oldest
	}
	r.idle = append(r.idle, d)
}

// content reads one entry. It implements io.ReadSeekCloser.
type content struct {
	ctx    context.Context
	e      *Entry
	d      *decoder
	pos    int64 // in the entry
	sum    uint32
	summed int64 // bytes covered by sum, while contiguous from the start
	err    error
	guard  core.Guard
}

// Open returns the entry's content, decoded. The CRC-32 is checked when the end
// is reached by reading from the start. The result also implements io.Seeker:
// seeking backwards decodes the folder again from its start. An entry without
// content, a directory or an anti item among them, is empty. Close may be called
// while a Read is running: it does not wait, and that Read may still give data
// or an error. A second Close does nothing and returns nil, and a Read after
// Close returns an error matching fs.ErrClosed.
//
// An encrypted entry opened without a password is a PasswordError; a wrong
// password may show only when the content is read.
func (e *Entry) Open() (io.ReadCloser, error) { return e.OpenContext(context.Background()) }

// OpenContext is Open; reads stop with ctx's error when ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := &content{ctx: ctx, e: e}
	if e.Size > 0 {
		d, err := e.r.take(ctx, e.Folder, e.FolderOffset, e.Name)
		if err != nil {
			return nil, err
		}
		c.d = d
	}
	return c, nil
}

// Append appends the entry's whole content to dst and returns the extended
// slice. On error it returns dst as it was passed.
func (e *Entry) Append(dst []byte) ([]byte, error) { return e.AppendContext(context.Background(), dst) }

// AppendContext is Append, stopping with ctx's error when ctx is done.
func (e *Entry) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	rc, err := e.OpenContext(ctx)
	if err != nil {
		return dst, err
	}
	defer rc.Close()
	// The declared size is not trusted with a large allocation.
	out := slices.Grow(dst, int(min(e.Size, 1<<22))+1)
	out, err = appendAll(ctx, out, rc)
	if err != nil {
		return dst, err
	}
	return out, nil
}

// Read implements io.Reader.
func (c *content) Read(p []byte) (int, error) {
	if err := c.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	// Not deferred: a panic in the source leaves the decoder part way through a
	// step, so Close must not hand it to another entry.
	n, err := c.read(p)
	c.leave()
	return n, err
}

func (c *content) read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	e := c.e
	if c.pos >= e.Size {
		if err := c.verify(); err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := c.position(); err != nil {
		return 0, err
	}
	p = p[:min(int64(len(p)), e.Size-c.pos)]
	n, err := c.d.out.Read(p)
	c.d.off += int64(n)
	if c.pos == c.summed && !e.r.cfg.skipChecksum {
		c.sum = crc32.Update(c.sum, crc32.IEEETable, p[:n])
		c.summed += int64(n)
	}
	c.pos += int64(n)
	if err == io.EOF {
		if c.pos < e.Size {
			err = formatError(-1, e.Name, "as much content as the folder declares")
		} else {
			err = nil
		}
	}
	if err != nil {
		return n, c.broke(err)
	}
	if c.pos == e.Size {
		if err := c.verify(); err != nil {
			return n, err
		}
		e.r.put(c.d) // the next entry of the folder may follow on
		c.d = nil
	}
	return n, nil
}

// position brings the decoder to the entry's read position. Its errors are
// final: the caller returns them as they are.
func (c *content) position() error {
	e := c.e
	if err := e.r.damaged(e); err != nil {
		return c.fail(err) // recorded where the decoding failed, not again here
	}
	at := e.FolderOffset + c.pos
	if c.d != nil && c.d.off > at {
		e.r.put(c.d)
		c.d = nil
	}
	if c.d == nil {
		d, err := e.r.take(c.ctx, e.Folder, at, e.Name)
		if err != nil {
			return c.fail(err)
		}
		c.d = d
	}
	if c.d.off < at {
		buf := make([]byte, min(at-c.d.off, 1<<16))
		for c.d.off < at {
			if err := c.ctx.Err(); err != nil {
				return err // the decoder is sound and stays with this reader
			}
			n, err := c.d.out.Read(buf[:min(int64(len(buf)), at-c.d.off)])
			c.d.off += int64(n)
			if err == io.EOF && c.d.off < at {
				err = formatError(-1, e.Name, "as much content as the folder declares")
			}
			if err != nil && err != io.EOF {
				return c.broke(err)
			}
		}
	}
	return nil
}

// verify compares the CRC once the whole entry has been summed.
func (c *content) verify() error {
	e := c.e
	if c.summed != e.Size || !e.HasCRC32 || e.Type == TypeDir || e.r.cfg.skipChecksum || c.sum == e.CRC32 {
		return nil
	}
	// The folder decodes; only this entry's content is wrong.
	if c.d != nil {
		e.r.put(c.d)
		c.d = nil
	}
	return c.fail(&ChecksumError{Format: formatName, Entry: e.Name, Offset: -1, Checksum: "CRC-32"})
}

// broke drops the decoder, which err came out of: a decoder that has failed is
// never used again. A context's error, from the source, fails this call only;
// any other is remembered for the folder and is permanent.
func (c *content) broke(err error) error {
	d := c.d
	c.d = nil
	d.pipe.close()
	if canceled(err) {
		return err
	}
	err = c.fail(err)
	c.e.r.record(c.e.Folder, d.off, err)
	return err
}

// fail makes err permanent for this reader, unless it is a context's. In an
// encrypted folder bad content means a wrong password, as far as anyone can
// tell.
func (c *content) fail(err error) error {
	if canceled(err) {
		return err
	}
	if (errors.Is(err, ErrFormat) || errors.Is(err, ErrChecksum)) && c.e.r.encrypted(c.e.Folder) {
		err = &PasswordError{Format: formatName, Entry: c.e.Name, Wrong: true}
	}
	c.err = err
	return err
}

func canceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (r *Reader) encrypted(folder int) bool {
	return folder >= 0 && slices.ContainsFunc(r.main.folders[folder].Coders, func(c Coder) bool { return c.Method == AES })
}

// Seek implements io.Seeker. It only sets the position; the decoding happens at
// the next Read.
func (c *content) Seek(offset int64, whence int) (int64, error) {
	if err := c.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer c.leave()
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += c.pos
	case io.SeekEnd:
		offset += c.e.Size
	default:
		return 0, errors.New("7z: invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("7z: negative position")
	}
	c.pos = offset
	return offset, nil
}

// Close implements io.Closer. It keeps the decoder for a later entry, or
// leaves that to a Read that is running.
func (c *content) Close() error {
	if c.guard.Close() {
		c.release()
	}
	return nil
}

// leave ends a Read or Seek.
func (c *content) leave() {
	if c.guard.Leave() {
		c.release()
	}
}

func (c *content) release() {
	if c.d != nil {
		c.e.r.put(c.d)
		c.d = nil
	}
	c.guard.Released()
}
