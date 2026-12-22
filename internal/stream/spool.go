package stream

import (
	"context"
	"io"
)

// Spool holds what a writer can only emit later: in memory, or in a file the
// caller supplies. The zero Spool holds in memory.
type Spool struct {
	f    io.ReadWriteSeeker
	base int64 // position in f of the first byte held
	n    int64
	mem  [][]byte // grows without moving what it holds
}

// SetFile makes the Spool hold its bytes in f, from f's current position on.
// It must be called before the first Write.
func (s *Spool) SetFile(f io.ReadWriteSeeker) error {
	at, err := f.Seek(0, io.SeekCurrent)
	s.f, s.base = f, at
	return err
}

// Len returns the number of bytes held.
func (s *Spool) Len() int64 { return s.n }

// Write implements io.Writer.
func (s *Spool) Write(p []byte) (int, error) {
	if s.f != nil {
		n, err := s.f.Write(p)
		s.n += int64(n)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		return n, err
	}
	n := len(p)
	for len(p) > 0 {
		last := len(s.mem) - 1
		if last < 0 || len(s.mem[last]) == cap(s.mem[last]) {
			size := 4 << 10
			if last >= 0 {
				size = min(2*cap(s.mem[last]), 1<<20)
			}
			s.mem = append(s.mem, make([]byte, 0, size))
			last++
		}
		m := min(len(p), cap(s.mem[last])-len(s.mem[last]))
		s.mem[last] = append(s.mem[last], p[:m]...)
		p = p[m:]
	}
	s.n += int64(n)
	return n, nil
}

// CopyTo writes everything held to w, stopping with ctx's error when ctx is
// done.
func (s *Spool) CopyTo(ctx context.Context, w io.Writer) error {
	if s.f != nil {
		if _, err := s.f.Seek(s.base, io.SeekStart); err != nil {
			return err
		}
		return Copy(ctx, w, s.f, s.n)
	}
	for _, c := range s.mem {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := w.Write(c); err != nil {
			return err
		}
	}
	return nil
}
