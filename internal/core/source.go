package core

import (
	"errors"
	"io"
)

// Source is random-access input of a known size. Offsets and lengths taken from
// the input are checked against that size before anything is read.
type Source struct {
	R      io.ReaderAt
	Size   int64
	Format string // for errors
}

// Check reports a FormatError unless the n bytes at off lie inside the input.
// expected says what should be there.
func (s Source) Check(off, n int64, expected string) error {
	if off < 0 || n < 0 {
		return &FormatError{Format: s.Format, Offset: -1, Expected: expected}
	}
	if off > s.Size || n > s.Size-off {
		return s.truncated(off, expected)
	}
	return nil
}

// ReadFull fills p from off. Errors of the underlying reader are returned as
// they are, except an early end, which is a FormatError.
func (s Source) ReadFull(p []byte, off int64, expected string) error {
	if err := s.Check(off, int64(len(p)), expected); err != nil {
		return err
	}
	n, err := s.R.ReadAt(p, off)
	switch {
	case n == len(p):
		return nil // io.ReaderAt may report io.EOF with a full read
	case err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return s.truncated(off+int64(n), expected)
	}
	return err
}

func (s Source) truncated(off int64, expected string) error {
	return &FormatError{Format: s.Format, Offset: off, Expected: expected, Err: io.ErrUnexpectedEOF}
}
