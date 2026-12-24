package cab

import (
	"context"
	"encoding/binary"
	"errors"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/deflate"
	"recursiveai.org/go/onearchive/lzx"
)

const (
	blockHeaderSize = 8
	blockSize       = 32768 // the most one data block decompresses to
	mszipHistory    = 32768
	maxIdle         = 2
)

// checkFolder refuses a folder that cannot be decoded.
func (r *Reader) checkFolder(entry string, f *Folder) error {
	switch f.Method {
	case Stored, MSZIP:
		return nil
	case LZX:
		if f.WindowBits < lzx.MinWindowBits || f.WindowBits > lzx.MaxWindowBits {
			return &UnsupportedError{Format: formatName, Entry: entry, Feature: "LZX window outside 2^15 to 2^21 bytes"}
		}
		window := uint64(1) << f.WindowBits
		if err := core.CheckWindow(r.cfg.limits, formatName, window, DefaultMaxWindowSize); err != nil {
			return err
		}
		return core.CheckMemory(r.cfg.limits, formatName, window, Unlimited)
	case Quantum:
		return &UnsupportedError{Format: formatName, Entry: entry, Feature: "Quantum compression"}
	}
	return &UnsupportedError{Format: formatName, Entry: entry, Feature: "compression " + f.Method.String()}
}

// failure is where a folder's content stopped decoding, and why. Files that
// start there or later fail at once: decoding the folder again for each of them
// would cost the folder's size each time.
type failure struct {
	at  int64
	err error
}

// damaged returns the folder's failure for a file that starts at or after it.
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
		!errors.Is(err, ErrUnsupported) {
		return // the source or the caller failed, not the content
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

// renamed is err as an error of the named file.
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
	case *UnsupportedError:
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

// decoder decompresses one folder block by block and holds the last one.
type decoder struct {
	r      *Reader
	folder int

	next  int   // index of the block to decode
	off   int64 // its offset in the cabinet
	end   int64 // folder offset after block
	block []byte

	packed  []byte // a block as stored, after its header
	history []byte // MSZIP: the content before the next block
	lzx     *lzx.Decoder
	meter   core.Meter
	used    int64 // bytes of blocks read, headers included
}

func (d *decoder) rewind() {
	f := &d.r.folders[d.folder]
	d.next, d.off, d.end, d.used = 0, f.DataOffset, 0, 0
	d.block, d.history = d.block[:0], d.history[:0]
	if d.lzx != nil {
		d.lzx.Reset()
	}
	l := d.r.cfg.limits
	// The files' sizes were bounded when they were listed.
	l.MaxTotalSize = Unlimited
	d.meter = core.NewMeter(l, formatName, "")
}

// take returns a decoder of the folder, preferring one that has not passed the
// folder offset at.
func (r *Reader) take(folder int, at int64) *decoder {
	r.mu.Lock()
	best := -1
	for i, d := range r.idle {
		if d.folder == folder && d.end-int64(len(d.block)) <= at && (best < 0 || d.end > r.idle[best].end) {
			best = i
		}
	}
	var d *decoder
	if best >= 0 {
		d = r.idle[best]
		r.idle = append(r.idle[:best], r.idle[best+1:]...)
	}
	r.mu.Unlock()
	if d == nil {
		d = &decoder{r: r, folder: folder}
		d.rewind()
	}
	return d
}

func (r *Reader) put(d *decoder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.idle) >= maxIdle {
		r.idle = append(r.idle[:0], r.idle[1:]...) // drop the oldest
	}
	r.idle = append(r.idle, d)
}

// at returns the decoded bytes from folder offset off to the end of their
// block, which stay valid until the next call. off must not lie before the block
// held.
func (d *decoder) at(ctx context.Context, off int64, entry string) ([]byte, error) {
	for off >= d.end {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := d.end
		if err := d.decode(entry); err != nil {
			d.r.record(d.folder, start, err)
			return nil, err
		}
	}
	return d.block[int64(len(d.block))-(d.end-off):], nil
}

// decode reads and decompresses the next data block ([MS-CAB] 2.4).
func (d *decoder) decode(entry string) error {
	f := &d.r.folders[d.folder]
	if d.next >= f.Blocks {
		return formatError(d.off, entry, "enough data in the folder for the file")
	}
	var h [blockHeaderSize]byte
	if err := d.r.src.ReadFull(h[:], d.off, "a data block header"); err != nil {
		return err
	}
	sum, packed, size := le32(h[:]), int(le16(h[4:])), int(le16(h[6:]))
	switch {
	case size == 0:
		return &UnsupportedError{Format: formatName, Entry: entry, Feature: "data block continued in the next cabinet"}
	case size > blockSize:
		return formatError(d.off+6, entry, "a block of at most 32768 bytes of content")
	}
	reserve := d.r.header.DataReserveSize
	n := reserve + packed
	if cap(d.packed) < n {
		d.packed = make([]byte, n, max(n, blockSize+1024))
	}
	d.packed = d.packed[:n]
	if err := d.r.src.ReadFull(d.packed, d.off+blockHeaderSize, "a data block"); err != nil {
		return err
	}
	data := d.packed[reserve:]
	// Zero means no checksum was made.
	if sum != 0 && !d.r.cfg.skipChecksum && !checksumMatches(sum, h[4:], d.packed[:reserve], data) {
		return &ChecksumError{Format: formatName, Entry: entry, Offset: d.off, Checksum: "data block checksum"}
	}
	if d.block == nil {
		d.block = make([]byte, 0, blockSize)
	}

	switch f.Method {
	case Stored:
		if packed != size {
			return formatError(d.off+4, entry, "a stored block whose two sizes are equal")
		}
		d.block = append(d.block[:0], data...)
	case MSZIP:
		if len(data) < 2 || data[0] != 'C' || data[1] != 'K' {
			return formatError(d.off+int64(blockHeaderSize+reserve), entry, "the MSZIP signature CK")
		}
		out, err := deflate.Decompress(deflate.Raw, d.block[:0], data[2:],
			deflate.DecodeOptions{Dict: d.history, Limits: Limits{MaxTotalSize: int64(size)}})
		if err != nil {
			return d.badData(entry, "MSZIP data of the declared size", err)
		}
		if len(out) != size {
			return formatError(d.off+6, entry, "a block with as much content as declared")
		}
		d.block = out
		// Matches reach into the folder's last 32 KiB, whichever block they are in.
		if len(out) >= mszipHistory {
			d.history = append(d.history[:0], out[len(out)-mszipHistory:]...)
		} else {
			d.history = append(d.history, out...)
			if over := len(d.history) - mszipHistory; over > 0 {
				d.history = d.history[:copy(d.history, d.history[over:])]
			}
		}
	case LZX:
		if size != blockSize && d.next != f.Blocks-1 {
			return formatError(d.off+6, entry, "32768 bytes of content in every LZX block but the last")
		}
		if d.lzx == nil {
			z, err := lzx.NewDecoder(f.WindowBits, lzx.WithLimits(Limits{MaxTotalSize: Unlimited}))
			if err != nil {
				return err
			}
			d.lzx = z
		}
		out, _, err := d.lzx.DecodeFrame(d.block[:0], data, size)
		if err != nil {
			return d.badData(entry, "valid LZX data", err)
		}
		d.block = out
	}

	d.next++
	d.off += blockHeaderSize + int64(n)
	d.used += blockHeaderSize + int64(n)
	d.end += int64(size)
	return d.meter.Add(size, d.used)
}

// badData places a decompressor's error at the block in the cabinet.
func (d *decoder) badData(entry, expected string, err error) error {
	// The only limit given to them is the block's declared size.
	if errors.Is(err, ErrLimit) {
		return formatError(d.off+6, entry, "a block with no more content than declared")
	}
	e := &FormatError{Format: formatName, Entry: entry, Offset: d.off, Expected: expected, Err: err}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		e.Err = io.ErrUnexpectedEOF
	}
	return e
}

// checksumMatches verifies a block ([MS-CAB] 2.4 and 3.1): the data, then the
// header from cbData on, its reserved area included. cabextract leaves that area
// out, so a checksum made its way is accepted too.
func checksumMatches(sum uint32, sizes, reserve, data []byte) bool {
	of := checksum(0, data)
	if checksum(of, sizes) == sum {
		return true
	}
	if len(reserve) == 0 {
		return false
	}
	// The sizes are one whole word, so the area can be folded in after them.
	return checksum(checksum(of, sizes), reserve) == sum
}

// checksum folds p into sum ([MS-CAB] 3.1): the XOR of its 32-bit little-endian
// words, the last partial one built from the last byte down.
func checksum(sum uint32, p []byte) uint32 {
	for ; len(p) >= 4; p = p[4:] {
		sum ^= binary.LittleEndian.Uint32(p)
	}
	var tail uint32
	for _, c := range p {
		tail = tail<<8 | uint32(c)
	}
	return sum ^ tail
}
