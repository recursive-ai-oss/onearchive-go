package deflate

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// Reader decodes units from an io.Reader. The zero value needs Reset.
type Reader struct {
	decoder
	window []byte
	rp     int // window[rp:op] is decoded and not yet read
	err    error
	guard  core.Guard
}

// Options returns the options, which may be changed before Reset.
func (r *Reader) Options() *DecodeOptions { return &r.opt }

// Reset starts reading from src, keeping the options and buffers.
func (r *Reader) Reset(f Format, src io.Reader) {
	// The window, and room to decode into.
	if n := 3 * f.window(); len(r.window) != n {
		r.window = make([]byte, n)
	}
	r.reset(f)
	r.resetInput(src, nil)
	r.rp, r.err = 0, nil
	r.guard.Reopen()
}

// decode produces more output or sets r.err. All earlier output has been read.
func (r *Reader) decode() {
	if history := r.formatID.window(); len(r.window)-r.op < history {
		// Keep the last window as history.
		n := r.op - history
		r.op = copy(r.window, r.window[n:r.op])
		r.base = max(r.base-n, 0)
		r.rp = r.op
	}
	r.delivered = r.op
	end := len(r.window)
	if room := r.meter.Room(); room < int64(end-r.op) {
		end = r.op + int(room)
	}
	r.out = r.window[:end]
	from := r.op
	s := r.step()
	if err := r.meter.Add(r.op-from, r.offset()); err != nil {
		r.err, r.rp = err, r.op
		return
	}
	switch s {
	case stFull:
		if r.meter.Room() == 0 {
			r.err = r.meter.Add(1, r.offset())
		}
	case stEnd:
		r.err = io.EOF
	case stError:
		r.err = r.decodeErr
	}
}

// leave ends a call that Enter began.
func (r *Reader) leave() {
	if r.guard.Leave() {
		_ = r.close()
		r.guard.Released()
	}
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if err := r.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer r.leave()
	return r.doRead(p)
}

func (r *Reader) doRead(p []byte) (int, error) {
	if r.window == nil {
		return 0, fs.ErrClosed
	}
	for r.rp == r.op {
		if r.err != nil {
			return 0, r.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		r.decode()
	}
	n := copy(p, r.window[r.rp:r.op])
	r.rp += n
	return n, nil
}

// WriteTo implements io.WriterTo.
func (r *Reader) WriteTo(w io.Writer) (total int64, err error) {
	if err := r.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer r.leave()
	return r.doWriteTo(w)
}

func (r *Reader) doWriteTo(w io.Writer) (total int64, err error) {
	if r.window == nil {
		return 0, fs.ErrClosed
	}
	for {
		if r.rp < r.op {
			n, err := w.Write(r.window[r.rp:r.op])
			total += int64(n)
			r.rp += n
			if err == nil && r.rp < r.op {
				err = io.ErrShortWrite
			}
			if err != nil {
				return total, err
			}
		}
		if r.err == io.EOF {
			return total, nil
		}
		if r.err != nil {
			return total, r.err
		}
		r.decode()
	}
}

// Close releases the reader until the next Reset and reports the decoding error
// met, if any. It does not close the source.
func (r *Reader) Close() error {
	if !r.guard.Close() {
		return nil
	}
	defer r.guard.Released()
	return r.close()
}

func (r *Reader) close() error {
	err := r.err
	r.window, r.src, r.out = nil, nil, nil
	r.rp, r.op = 0, 0
	if err == io.EOF {
		return nil
	}
	return err
}

// Next moves on to the unit after the one that ended with io.EOF. It returns
// io.EOF if the input has no more.
func (r *Reader) Next() error {
	if err := r.guard.Enter(fs.ErrClosed); err != nil {
		return err
	}
	defer r.leave()
	return r.doNext()
}

func (r *Reader) doNext() error {
	if r.window == nil {
		return fs.ErrClosed
	}
	if r.err != io.EOF || r.rp < r.op {
		if r.err != nil && r.err != io.EOF {
			return r.err
		}
		return errors.New(r.format + ": Next before the end of the current stream")
	}
	if r.stage != stageBetween {
		return io.EOF
	}
	r.delivered = r.op
	if r.IEnd == r.IP {
		switch r.read() {
		case stEnd:
			return io.EOF
		case stError:
			r.err = r.decodeErr
			return r.err
		}
	}
	if r.zeroNext() {
		r.stage = stagePadding
		if r.padding() == stError {
			r.err = r.decodeErr
			return r.err
		}
		return io.EOF
	}
	r.stage, r.err = stageStart, nil
	return nil
}

// Header returns the current member's header, reading it first if need be.
func (r *Reader) Header() (GzipHeader, error) {
	if err := r.guard.Enter(fs.ErrClosed); err != nil {
		return GzipHeader{}, err
	}
	defer r.leave()
	return r.doHeader()
}

func (r *Reader) doHeader() (GzipHeader, error) {
	if r.window == nil {
		return GzipHeader{}, fs.ErrClosed
	}
	if r.stage == stageStart && r.err == nil {
		r.delivered = r.op
		if r.start() == stError {
			r.err = r.decodeErr
		}
	}
	if r.stage == stageStart {
		return GzipHeader{}, r.err
	}
	return r.header, nil
}

// InputOffset is the number of input bytes used so far.
func (r *Reader) InputOffset() int64 { return r.offset() }

// Buffered returns the bytes read from the source and not used. They stay valid
// until the next call of another method.
func (r *Reader) Buffered() []byte {
	if r.window == nil {
		return nil
	}
	return r.In[r.IP-int(r.NB/8) : r.IEnd]
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

// Decompress appends all the content of src to dst and returns the result. It
// does not allocate if dst has room. On error dst is returned as it was.
func Decompress(f Format, dst, src []byte, opt DecodeOptions) ([]byte, error) {
	d := decoders.Get().(*decoder)
	defer func() {
		// Drop every reference to the caller's memory.
		d.In, d.out, d.dict, d.opt = nil, nil, nil, DecodeOptions{}
		d.header, d.decodeErr = GzipHeader{}, nil
		decoders.Put(d)
	}()
	d.opt = opt
	d.reset(f)
	d.resetInput(nil, src)
	full := dst[:cap(dst)]
	d.op = len(dst)
	for {
		end := len(full)
		if room := d.meter.Room(); room < int64(end-d.op) {
			end = d.op + int(room)
		}
		// With a ratio limit, judge it before decoding much further.
		if opt.Limits.MaxExpansionRatio > 0 {
			end = min(end, d.op+1<<20)
		}
		d.out = full[:end]
		from := d.op
		s := d.step()
		if err := d.meter.Add(d.op-from, d.offset()); err != nil {
			return dst, err
		}
		switch s {
		case stEnd:
			return full[:d.op], nil
		case stFull:
			room := d.meter.Room()
			if room == 0 {
				return dst, d.meter.Add(1, d.offset())
			}
			if d.op == len(full) {
				full = grow(f, full, d.op-len(dst), src, room)
			}
		default:
			return dst, d.decodeErr
		}
	}
}

// grow returns a larger copy of the full buffer, of which the last used bytes
// are output and room more are allowed.
func grow(f Format, full []byte, used int, src []byte, room int64) []byte {
	want := max(2*used, 4096)
	if used == 0 {
		guess := 4 * min(len(src), 16<<20)
		// A gzip trailer states the size; believe it only if Deflate could
		// have produced it.
		if f == Gzip && len(src) >= 18 {
			if n := int64(binary.LittleEndian.Uint32(src[len(src)-4:])); n <= 1100*int64(len(src)) && n <= 1<<30 {
				guess = int(n) + fastOut
			}
		}
		want = max(want, guess)
	}
	if int64(want) > room {
		want = int(room)
	}
	out := make([]byte, len(full)+want)
	copy(out, full)
	return out
}
