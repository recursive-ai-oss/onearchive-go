// Package pull turns a decoder that advances in steps into the methods of a
// reader.
package pull

import (
	"io"
	"io/fs"
)

// Reader hands out what the steps of a decoder return. The zero value is closed.
type Reader struct {
	step    func() ([]byte, error)
	pending []byte
	open    bool
	err     error
}

// Reset starts over. step decodes some more, possibly nothing, and returns it,
// valid until the next step, or the error that ends the data.
func (r *Reader) Reset(step func() ([]byte, error)) {
	r.step, r.pending, r.open, r.err = step, nil, true, nil
}

// Read implements io.Reader. Input that ends early gives an error matching
// io.ErrUnexpectedEOF, never io.EOF. An error is permanent until Reset.
func (r *Reader) Read(p []byte) (int, error) {
	if !r.open {
		return 0, fs.ErrClosed
	}
	for len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if len(p) == 0 {
			return 0, nil
		}
		r.pending, r.err = r.step()
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// WriteTo implements io.WriterTo, so that io.Copy needs no buffer of its own.
func (r *Reader) WriteTo(w io.Writer) (total int64, err error) {
	if !r.open {
		return 0, fs.ErrClosed
	}
	for {
		if len(r.pending) > 0 {
			n, err := w.Write(r.pending)
			total += int64(n)
			r.pending = r.pending[n:]
			if err == nil && len(r.pending) > 0 {
				err = io.ErrShortWrite
			}
			if err != nil {
				return total, err
			}
			continue
		}
		if r.err == io.EOF {
			return total, nil
		}
		if r.err != nil {
			return total, r.err
		}
		r.pending, r.err = r.step()
	}
}

// Advance takes one step if none has been taken whose data is still unread, and
// returns the error met so far.
func (r *Reader) Advance() error {
	if !r.open {
		return fs.ErrClosed
	}
	if len(r.pending) == 0 && r.err == nil {
		r.pending, r.err = r.step()
	}
	return r.err
}

// Open reports whether Reset has been called and Close has not since.
func (r *Reader) Open() bool { return r.open }

// Close drops what is pending and returns the error met, unless it was the end.
func (r *Reader) Close() error {
	err := r.err
	r.step, r.pending, r.open = nil, nil, false
	if err == io.EOF {
		return nil
	}
	return err
}
