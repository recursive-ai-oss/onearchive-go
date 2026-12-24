package zip

import (
	"context"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// content delivers one entry's data and checks it against what is declared.
type content struct {
	ctx  context.Context
	name string
	off  int64 // of the local header, for errors

	src io.Reader // the data as stored, or decoded by dec
	dec decoder   // nil for a stored entry

	size, csize int64 // declared; -1 if not known
	n           int64 // delivered
	crc, want   uint32
	sum         bool // check the CRC-32
	err         error

	// meter, when set, is charged for the output of an entry of unknown size.
	meter func(n int, consumed int64) error
	// crypt, when set, is what decrypts the data under src.
	crypt *decrypter
	// finish, when set, runs at the end of the data and supplies the declared
	// values that follow it.
	finish func(c *content) error
	// note, when set, is told the error that ends the data.
	note func(error)
}

func (c *content) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	// One byte over the declared size is enough to see that there is more.
	if c.size >= 0 && int64(len(p)) > c.size-c.n {
		p = p[:c.size-c.n+1]
	}
	n, err := c.src.Read(p)
	if c.size >= 0 && int64(n) > c.size-c.n {
		n, err = int(c.size-c.n), formatError(c.name, c.off, "no more data than the declared size")
	}
	if c.meter != nil {
		if lerr := c.meter(n, c.dec.consumed()); lerr != nil {
			n, err = 0, lerr
		}
	}
	c.n += int64(n)
	if c.sum {
		c.crc = crc32.Update(c.crc, crc32.IEEETable, p[:n])
	}
	switch {
	case err == io.EOF:
		c.err = c.verify()
	case err != nil:
		c.err = c.wrap(err)
	}
	if c.note != nil && c.err != nil && c.err != io.EOF {
		c.note(c.err)
	}
	return n, c.err
}

// verify returns io.EOF if the data was as declared.
func (c *content) verify() error {
	// The authentication code first: the decoder may not have read all the data.
	if c.crypt != nil {
		if err := c.crypt.verify(); err != nil {
			return err
		}
	}
	if c.finish != nil {
		if err := c.finish(c); err != nil {
			return err
		}
	}
	switch {
	case c.size >= 0 && c.n != c.size:
		return formatError(c.name, c.off, "as much data as the declared size")
	case c.csize >= 0 && c.dec != nil && c.dec.consumed() >= 0 && c.dec.consumed() != c.csize:
		return formatError(c.name, c.off, "a compressed stream that fills the compressed size")
	case c.sum && c.crc != c.want:
		return &ChecksumError{Format: format, Entry: c.name, Offset: c.off, Checksum: "CRC-32"}
	}
	return io.EOF
}

// wrap names the entry in a decoder's complaint about its input.
func (c *content) wrap(err error) error { return entryError(c.name, c.off, err) }

func entryError(name string, off int64, err error) error {
	var fe *FormatError
	if errors.As(err, &fe) && fe.Format != format {
		return &FormatError{Format: format, Entry: name, Offset: off, Expected: fe.Expected, Err: fe.Err}
	}
	return err
}

func (c *content) release() {
	if c.dec != nil {
		c.dec.release()
		c.dec = nil
	}
	c.src, c.err = nil, fs.ErrClosed
}

// entryReader is what Entry.Open returns.
type entryReader struct {
	content
	guard core.Guard
}

func (r *entryReader) Read(p []byte) (int, error) {
	if err := r.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	n, err := r.content.Read(p)
	if r.guard.Leave() {
		r.release()
		r.guard.Released()
	}
	return n, err
}

// Close gives the decoder back, or leaves that to a Read that is running.
func (r *entryReader) Close() error {
	if r.guard.Close() {
		r.release()
		r.guard.Released()
	}
	return nil
}

func unsupported(name, feature string) error {
	return &UnsupportedError{Format: format, Entry: name, Feature: feature}
}

// codecOf returns the codec of a compression method, which is nil for Store.
func codecOf(name string, method Method) (*codec, error) {
	if method == Store {
		return nil, nil
	}
	if c := codecs[method]; c != nil {
		return c, nil
	}
	return nil, unsupported(name, "compression method "+strings.TrimPrefix(method.String(), "method "))
}

// encryption says how the data is protected: nil if it is not, else what
// decrypting it takes. It also returns the method that compresses the data.
func (st *stored) encryption(name string, off int64) (*cryptoInfo, Method, error) {
	if st.method != AES && st.flags&(FlagEncrypted|FlagStrong) == 0 {
		return nil, st.method, nil
	}
	if st.flags&FlagStrong != 0 {
		return nil, 0, unsupported(name, "strong encryption")
	}
	k := &cryptoInfo{flags: st.flags, crc: st.crc, dosTime: st.dosTime}
	if st.method != AES {
		return k, st.method, nil
	}
	if st.aes.strength == 0 || st.flags&FlagEncrypted == 0 {
		return nil, 0, formatError(name, off, "an encrypted entry with a WinZip AES field of version 1 or 2")
	}
	k.aes = st.aes
	return k, st.aes.method, nil
}

// dataOffset checks the local header (APPNOTE 4.3.7) against the directory and
// returns where the data starts.
func (e *Entry) dataOffset(ctx context.Context) (int64, error) {
	if e.st.data > 0 {
		return e.st.data, nil
	}
	data, err := e.statedData()
	if e.r.cfg.recovery && !e.st.cut && (err != nil || !e.lands(data)) {
		if found, ok := e.relocate(ctx); ok {
			return found, nil
		}
	}
	return data, err
}

// statedData is where the local header says the data starts.
func (e *Entry) statedData() (int64, error) {
	bad := func(expected string) (int64, error) { return 0, formatError(e.Name, e.Offset, expected) }
	st := &e.st
	n := int64(localLen + len(st.name))
	if n > st.end-e.Offset {
		return bad("a local header that ends before the next entry")
	}
	head := make([]byte, n)
	if err := e.r.src.ReadFull(head, e.Offset, "a local file header"); err != nil {
		return 0, err
	}
	if le32(head) != sigLocal {
		return bad("a local file header")
	}
	flags := le16(head[6:])
	if Method(le16(head[8:])) != st.method || int(le16(head[26:])) != len(st.name) ||
		string(head[localLen:]) != string(st.name) || (flags^st.flags)&FlagEncrypted != 0 {
		return bad("a local header that agrees with the central directory")
	}
	extraLen := int64(le16(head[28:]))
	data := e.Offset + n + extraLen
	if data > st.end || !st.cut && st.csize > st.end-data {
		return bad("data that ends before the next entry")
	}
	if flags&FlagDataDescriptor != 0 || st.flags&FlagDataDescriptor != 0 {
		return data, nil
	}
	csize, size := uint64(le32(head[18:])), uint64(le32(head[22:]))
	if csize == max32 || size == max32 {
		extra := make([]byte, extraLen)
		if err := e.r.src.ReadFull(extra, e.Offset+n, "a local extra field"); err != nil {
			return 0, err
		}
		if !zip64Fields(extra, &size, &csize, nil, nil) {
			return bad("ZIP64 sizes in the local header")
		}
	}
	if le32(head[14:]) != st.crc || csize != uint64(st.csize) || size != uint64(st.size) {
		return bad("local sizes and CRC-32 that agree with the central directory")
	}
	return data, nil
}

// wholeData is dataOffset for a caller that needs all the stored bytes.
func (e *Entry) wholeData(ctx context.Context) (int64, error) {
	if e.st.cut {
		return 0, formatError(e.Name, e.Offset, "all of the entry's data")
	}
	return e.dataOffset(ctx)
}

// prepare checks that the entry can be decoded and returns its codec and where
// its data starts.
func (e *Entry) prepare(ctx context.Context) (*codec, int64, error) {
	if e.r == nil {
		return nil, 0, fs.ErrInvalid // not from a Reader
	}
	k, method, err := e.st.encryption(e.Name, e.Offset)
	if err != nil {
		return nil, 0, err
	}
	c, err := codecOf(e.Name, method)
	if err != nil {
		return nil, 0, err
	}
	// The data is held to the declared size, so the ratio can be judged from
	// the sizes, before anything is decoded.
	// A stored entry that was cut off cannot give more than is left of the
	// input, whatever its header declares.
	size := e.st.size
	if e.st.cut && c == nil {
		size = min(size, e.st.end-e.Offset)
	}
	m := core.NewMeter(e.r.cfg.limits, format, e.Name)
	if err := m.Add(int(min(size, math.MaxInt)), e.st.csize); err != nil {
		return nil, 0, err
	}
	data, err := e.dataOffset(ctx)
	if err != nil {
		return nil, 0, err
	}
	payload := e.st.csize
	if k != nil {
		if payload -= k.overhead(); payload < 0 {
			return nil, 0, formatError(e.Name, e.Offset, "room for the encryption header")
		}
	}
	if c == nil && !e.st.cut && e.st.size != payload {
		return nil, 0, formatError(e.Name, e.Offset, "equal sizes for a stored entry")
	}
	return c, data, nil
}

// newContent sets up the reading of a prepared entry. For an encrypted one it
// reads what precedes the data and checks the password.
func (e *Entry) newContent(ctx context.Context, c *codec, data int64) (content, error) {
	out := content{
		ctx: ctx, name: e.Name, off: e.Offset,
		src:  io.NewSectionReader(e.r.src.R, data, min(e.st.csize, e.st.end-data)),
		size: e.st.size, csize: e.st.csize,
		want: e.st.crc, sum: !e.r.cfg.skipChecksum,
	}
	if e.r.cfg.recovery {
		out.note = e.note
	}
	k, _, err := e.st.encryption(e.Name, e.Offset)
	if err != nil {
		return out, err
	}
	if k != nil {
		d, err := openDecrypter(out.src, *k, e.st.csize, e.r.cfg.password, e.Name, e.Offset)
		if err != nil {
			return out, err
		}
		out.src, out.crypt = d, d
		out.csize -= k.overhead()
		out.sum = out.sum && k.aes.version != 2 // AE-2 stores no CRC-32
	}
	if c != nil {
		out.dec = c.open(out.src, decodeInfo{limits: e.r.cfg.limits, size: e.st.size, flags: e.st.flags})
		out.src = out.dec
	}
	return out, nil
}

func (e *Entry) open(ctx context.Context) (rc io.ReadCloser, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, data, err := e.prepare(ctx)
	var r content
	if err == nil {
		r, err = e.newContent(ctx, c, data)
	}
	if err != nil {
		if e.r != nil {
			e.note(err)
		}
		return nil, err
	}
	return &entryReader{content: r}, nil
}

// Entries with more compressed bytes than this are decoded as a stream.
const maxOneShot = 16 << 20

// compressed holds buffers for the input of one-shot decoding.
var compressed = sync.Pool{New: func() any { return new([]byte) }}

func (e *Entry) appendTo(ctx context.Context, dst []byte) (result []byte, err error) {
	defer func() {
		if err != nil && e.r != nil {
			e.note(err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return dst, err
	}
	c, data, err := e.prepare(ctx)
	if err != nil {
		return dst, err
	}
	size, csize := e.st.size, e.st.csize
	// What a cut entry declares is not what it gives.
	room := int64(math.MaxInt - len(dst))
	if size > room && !e.st.cut {
		return dst, &LimitError{Format: format, Entry: e.Name, Limit: "MaxEntrySize", Max: math.MaxInt, Value: size}
	}
	// A declared size is believed for allocation only as far as the compressed
	// bytes could produce it.
	plausible := c == nil || size/c.maxRatio <= csize
	if e.st.cut {
		// Nor, of an entry that was cut off, further than the input goes.
		left := e.st.end - e.Offset
		plausible = size <= room && (size <= left || c != nil && size/c.maxRatio <= left)
	}
	plain := e.st.method != AES && e.st.flags&FlagEncrypted == 0
	switch {
	case e.st.cut:
		// Only the stream stops where the data does.
	case c == nil && plain:
		out := slices.Grow(dst, int(size))[:len(dst)+int(size)]
		if err := e.r.src.ReadFull(out[len(dst):], data, "entry data"); err != nil {
			return dst, err
		}
		if !e.r.cfg.skipChecksum && crc32.ChecksumIEEE(out[len(dst):]) != e.st.crc {
			return dst, &ChecksumError{Format: format, Entry: e.Name, Offset: e.Offset, Checksum: "CRC-32"}
		}
		return out, nil

	case plain && c != nil && c.append != nil && csize <= maxOneShot && plausible && (size <= maxOneShot || ctx.Done() == nil):
		var src []byte
		if e.r.mem != nil {
			src = e.r.mem[data : data+csize]
		} else {
			buf := compressed.Get().(*[]byte)
			defer func() {
				if cap(*buf) <= 1<<20 {
					compressed.Put(buf)
				}
			}()
			*buf = slices.Grow((*buf)[:0], int(csize))[:csize]
			src = *buf
			if err := e.r.src.ReadFull(src, data, "entry data"); err != nil {
				return dst, err
			}
		}
		out, err := c.append(slices.Grow(dst, int(size)), src, size)
		switch {
		case errors.Is(err, ErrLimit):
			return dst, formatError(e.Name, e.Offset, "no more data than the declared size")
		case err != nil:
			return dst, entryError(e.Name, e.Offset, err)
		case int64(len(out)-len(dst)) != size:
			return dst, formatError(e.Name, e.Offset, "as much data as the declared size")
		case !e.r.cfg.skipChecksum && crc32.ChecksumIEEE(out[len(dst):]) != e.st.crc:
			return dst, &ChecksumError{Format: format, Entry: e.Name, Offset: e.Offset, Checksum: "CRC-32"}
		}
		return out, nil
	}

	r, err := e.newContent(ctx, c, data)
	if err != nil {
		return dst, err
	}
	defer r.release()
	out := dst
	if plausible {
		out = slices.Grow(out, int(size))
	}
	for {
		if len(out) == cap(out) {
			// When the content is complete this only has to find its end.
			if int64(len(out)-len(dst)) == size {
				var one [1]byte
				n, err := r.Read(one[:])
				if n == 0 && err == io.EOF {
					return out, nil
				}
				if err != nil {
					return dst, err
				}
				continue
			}
			out = slices.Grow(out, 1<<16)
		}
		n, err := r.Read(out[len(out):min(cap(out), len(out)+1<<20)])
		out = out[:len(out)+n]
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return dst, err
		}
	}
}

func (e *Entry) openRaw() (io.Reader, error) {
	l := e.r.cfg.limits
	var total int64
	if err := core.AddSize(l, format, e.Name, uint64(e.st.csize), &total); err != nil {
		return nil, err
	}
	data, err := e.wholeData(context.Background())
	if err != nil {
		e.note(err)
		return nil, err
	}
	return io.NewSectionReader(e.r.src.R, data, e.st.csize), nil
}
