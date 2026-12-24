package filter

import (
	"io"
	"io/fs"

	"recursiveai.org/go/onearchive/internal/core"
)

const bufferSize = 32 << 10

// Reader converts what it reads from another reader. It reads ahead. It is not
// safe for concurrent use.
type Reader struct {
	r        io.Reader
	c        Converter
	buf      []byte
	rp, done int // buf[rp:done] is converted and not yet read
	n        int // buf[done:n] is not yet converted
	err      error
	open     bool
	guard    core.Guard
}

// NewReader returns a Reader of the data of r passed through c, which it resets
// and then owns.
func NewReader(r io.Reader, c Converter) *Reader {
	z := &Reader{c: c}
	z.Reset(r)
	return z
}

// Reset starts over on r, resetting the Converter.
func (z *Reader) Reset(r io.Reader) {
	if z.buf == nil {
		z.buf = make([]byte, bufferSize)
	}
	z.r, z.rp, z.done, z.n, z.err, z.open = r, 0, 0, 0, nil, true
	z.c.Reset()
	z.guard.Reopen()
}

// Read implements io.Reader. Errors of the underlying reader are returned as
// they are, after the data before them; the few bytes that were still waiting
// for more data are dropped unless the error is io.EOF.
func (z *Reader) Read(p []byte) (int, error) {
	if err := z.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	defer z.leave()
	return z.read(p)
}

func (z *Reader) read(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	for empty := 0; z.rp == z.done; {
		if z.err != nil {
			return 0, z.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		z.n = copy(z.buf, z.buf[z.done:z.n])
		z.rp, z.done = 0, 0
		if z.n == len(z.buf) {
			z.err = io.ErrShortBuffer // the Converter takes nothing
			continue
		}
		m, err := z.r.Read(z.buf[z.n:])
		z.n += m
		if m > 0 {
			z.done, empty = z.c.Convert(z.buf[:z.n]), 0
		} else if err == nil {
			if empty++; empty == 100 {
				err = io.ErrNoProgress
			}
		}
		if err != nil {
			z.err = err
			if err == io.EOF {
				z.done = z.n
			}
		}
	}
	k := copy(p, z.buf[z.rp:z.done])
	z.rp += k
	return k, nil
}

// Close makes further reads fail until Reset. It does not close the underlying
// reader.
func (z *Reader) Close() error {
	if z.guard.Close() {
		z.close()
		z.guard.Released()
	}
	return nil
}

// leave ends a Read.
func (z *Reader) leave() {
	if z.guard.Leave() {
		z.close()
		z.guard.Released()
	}
}

func (z *Reader) close() {
	z.r, z.open = nil, false
}

// Writer converts what is written to it and writes that to another writer. It
// is not safe for concurrent use.
type Writer struct {
	w    io.Writer
	c    Converter
	buf  []byte
	n    int // buf[:n] is waiting for more data
	err  error
	open bool
}

// NewWriter returns a Writer to w through c, which it resets and then owns.
// Close must be called to write the last bytes.
func NewWriter(w io.Writer, c Converter) *Writer {
	z := &Writer{c: c}
	z.Reset(w)
	return z
}

// Reset starts a new stream on w, resetting the Converter.
func (z *Writer) Reset(w io.Writer) {
	if z.buf == nil {
		z.buf = make([]byte, bufferSize)
	}
	z.w, z.n, z.err, z.open = w, 0, nil, true
	z.c.Reset()
}

func (z *Writer) emit(p []byte) {
	if len(p) == 0 || z.err != nil {
		return
	}
	n, err := z.w.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	z.err = err
}

// Write implements io.Writer. It does not modify p. An error is permanent until
// Reset.
func (z *Writer) Write(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	total := 0
	for total < len(p) && z.err == nil {
		k := copy(z.buf[z.n:], p[total:])
		total += k
		z.n += k
		done := z.c.Convert(z.buf[:z.n])
		if done == 0 && z.n == len(z.buf) {
			z.err = io.ErrShortBuffer // the Converter takes nothing
		}
		z.emit(z.buf[:done])
		z.n = copy(z.buf, z.buf[done:z.n])
	}
	return total, z.err
}

// Close writes the bytes still held back. It does not close the underlying
// writer. A Writer that has been closed stays closed until Reset.
func (z *Writer) Close() error {
	if z.open {
		z.open = false
		z.emit(z.buf[:z.n])
	}
	return z.err
}
