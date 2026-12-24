package core

import (
	"io"
	"io/fs"
	"sync/atomic"
)

type closedError string

func (e closedError) Error() string { return string(e) }
func (e closedError) Unwrap() error { return fs.ErrClosed }

// ClosedError returns the error of a closed reader: it says message and matches
// fs.ErrClosed.
func ClosedError(message string) error { return closedError(message) }

// ReadCloser returns a reader of r for content that has nothing to give back:
// Close only makes later reads fail with fs.ErrClosed, and may be called while
// a read is running. The result is an io.WriterTo if r is one.
func ReadCloser(r io.Reader) io.ReadCloser {
	c := &readCloser{r: r}
	if w, ok := r.(io.WriterTo); ok {
		return &writerToCloser{c, w}
	}
	return c
}

type readCloser struct {
	r      io.Reader
	closed atomic.Bool
}

func (c *readCloser) Read(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, fs.ErrClosed
	}
	return c.r.Read(p)
}

func (c *readCloser) Close() error {
	c.closed.Store(true)
	return nil
}

type writerToCloser struct {
	*readCloser
	w io.WriterTo
}

func (c *writerToCloser) WriteTo(w io.Writer) (int64, error) {
	if c.closed.Load() {
		return 0, fs.ErrClosed
	}
	return c.w.WriteTo(w)
}
