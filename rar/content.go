package rar

import (
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"slices"
	"sync/atomic"
)

// Open returns the content of a stored entry; a directory or link has none.
// Checksums are verified when the content has been read to its end. An entry
// that continues in another volume, and any entry of a source that cannot seek,
// can be read only before the next call to Next, and once.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads stop with ctx's error when ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	c, err := e.content(ctx)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Append appends the content to dst and returns the extended slice. On error it
// returns dst as it was passed.
func (e *Entry) Append(dst []byte) ([]byte, error) {
	return e.AppendContext(context.Background(), dst)
}

// AppendContext is Append, stopping with ctx's error when ctx is done.
func (e *Entry) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	c, err := e.content(ctx)
	if err != nil {
		return dst, err
	}
	// The size is a claim until the data is there, so it is not believed far.
	out := slices.Grow(dst, int(min(e.Size, 1<<20))+1)
	for {
		if len(out) == cap(out) {
			out = slices.Grow(out, 1<<16)
		}
		n, err := c.Read(out[len(out):cap(out)])
		out = out[:len(out)+n]
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return dst, err
		}
	}
}

var errNotCurrent = fmt.Errorf("rar: the entry can no longer be read: the reader has moved on: %w", fs.ErrClosed)

func (e *Entry) content(ctx context.Context) (*content, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := &content{ctx: ctx, e: e}
	if e.IsDir() || e.Redirection != NoRedirection {
		c.done = true
		return c, nil
	}
	switch {
	case e.Encrypted:
		return nil, unsupported(EncryptedEntry, e.Name, "encrypted entry")
	case e.Method != 0:
		err := unsupported(CompressedEntry, e.Name, fmt.Sprintf("compressed entry (method %d, dictionary %d KiB)",
			e.Method, e.DictionarySize>>10))
		err.Method, err.DictionarySize = e.Method, e.DictionarySize
		return nil, err
	}
	r := e.r
	if e.ra == nil && !r.at(e, e.volume, e.DataOffset) {
		return nil, errNotCurrent
	}
	c.part(e)
	return c, nil
}

// content reads one entry, part by part when it is split over volumes.
type content struct {
	ctx    context.Context
	e      *Entry
	off    int64 // of the next byte in the volume
	left   int64 // of this part
	read   int64 // of the whole content
	done   bool  // nothing is left to read or verify
	closed atomic.Bool
	err    error

	// The header of the part being read, and its checks: of the part alone
	// when the file goes on, of the whole file in the last one.
	head       *Entry
	crc, whole uint32
	hash, all  *blake2sp
}

func (c *content) part(head *Entry) {
	c.head, c.off, c.left, c.crc = head, head.DataOffset, head.PackedSize, 0
	if head.BLAKE2sp != nil && !c.e.r.cfg.skipChecksum {
		if c.hash == nil {
			c.hash = new(blake2sp)
		}
		c.hash.reset()
	}
}

func (c *content) fail(err error) error {
	c.err = err
	return err
}

// Read implements io.Reader.
func (c *content) Read(p []byte) (int, error) {
	switch {
	case c.closed.Load():
		return 0, fs.ErrClosed
	case c.err != nil:
		return 0, c.err
	}
	for {
		if c.done {
			return 0, io.EOF
		}
		if err := c.ctx.Err(); err != nil {
			return 0, err
		}
		if c.left > 0 {
			break
		}
		if err := c.endPart(); err != nil {
			return 0, c.fail(err)
		}
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := c.readData(p)
	p = p[:n]
	c.off, c.left, c.read = c.off+int64(n), c.left-int64(n), c.read+int64(n)
	if !c.e.r.cfg.skipChecksum {
		c.crc = crc32.Update(c.crc, crc32.IEEETable, p)
		c.whole = crc32.Update(c.whole, crc32.IEEETable, p)
		if c.head.BLAKE2sp != nil {
			c.hash.Write(p)
		}
		if c.all != nil {
			c.all.Write(p)
		}
	}
	if err != nil {
		return n, c.fail(err)
	}
	return n, nil
}

func (c *content) readData(p []byte) (int, error) {
	if c.e.ra != nil {
		n, err := c.e.ra.ReadAt(p, c.e.base+c.off)
		switch {
		case n == len(p):
			return n, nil
		case err == nil || err == io.EOF:
			return n, truncatedError(c.off+int64(n), c.e.Name, "the content of a stored file")
		}
		return n, err
	}
	r := c.e.r
	// Another reader of this entry, or Next, may have moved the source.
	if !r.at(c.e, c.head.volume, c.off) {
		return 0, errNotCurrent
	}
	n, err := r.src.read(p)
	r.left -= int64(n)
	if err == io.EOF {
		err = nil
		if n == 0 {
			err = truncatedError(c.off, c.e.Name, "the content of a stored file")
		}
	}
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

// at reports whether the source stands at offset off of the current entry e.
func (r *Reader) at(e *Entry, volume int, off int64) bool {
	return r.current == e && r.volume == volume && r.src.pos == off
}

// endPart verifies the part just read and goes on to the next one, if there is
// one.
func (c *content) endPart() error {
	more := c.head.ContinuesInNextVolume
	if err := c.verify(more); err != nil {
		return err
	}
	if !more {
		if !c.e.SizeUnknown && c.read != c.e.Size {
			return formatError(c.off, c.e.Name, "as much content as the file's header declares")
		}
		c.done = true
		return nil
	}
	r := c.e.r
	if !r.at(c.e, c.head.volume, c.off) {
		return errNotCurrent
	}
	// The whole file's hash is in the last header, so whether there is one is
	// known only there. Its parts have one when the last does.
	if c.head.BLAKE2sp != nil && !r.cfg.skipChecksum && c.all == nil {
		c.all = new(blake2sp)
		c.all.reset()
		*c.all = *c.hash
	}
	b, err := r.nextFile(c.ctx)
	if err == nil {
		head := &Entry{}
		if err = r.continuation(b, head); err == nil {
			head.volume = r.volume
			if head.Method != 0 || head.Encrypted {
				err = formatError(b.offset, c.e.Name, "a stored continuation of a stored file")
			}
			c.part(head)
		}
	}
	if err != nil {
		if err == io.EOF {
			err = truncatedError(c.off, c.e.Name, "the rest of a file that continues")
		}
		r.err, r.current = err, nil
	}
	return err
}

// verify checks the part just read against its header: the part's own data when
// the file goes on, the whole content otherwise.
func (c *content) verify(more bool) error {
	if c.e.r.cfg.skipChecksum {
		return nil
	}
	mismatch := func(name string) error {
		return &ChecksumError{Format: formatName, Entry: c.e.Name, Offset: c.head.HeaderOffset, Checksum: name}
	}
	crc := c.whole
	if more {
		crc = c.crc
	}
	if c.head.HasCRC32 && crc != c.head.CRC32 {
		return mismatch("CRC-32")
	}
	if want := c.head.BLAKE2sp; want != nil {
		h := c.hash
		if !more && c.all != nil {
			h = c.all
		}
		if sum := h.sum(); !bytes.Equal(sum[:], want) {
			return mismatch("BLAKE2sp")
		}
	}
	return nil
}

// Close implements io.Closer.
func (c *content) Close() error {
	c.closed.Store(true)
	return nil
}
