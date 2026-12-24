// Package closetest tests what a reader does when it is closed while a Read of
// it is running, over a source that blocks in the middle of that Read.
package closetest

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"sync/atomic"
	"testing"
)

// Source is an input whose next read, once armed, waits until it is let go.
type Source struct {
	r             *bytes.Reader
	armed         atomic.Bool
	blocked, goOn chan struct{}
}

// NewSource returns a Source of data.
func NewSource(data []byte) *Source {
	return &Source{r: bytes.NewReader(data), blocked: make(chan struct{}), goOn: make(chan struct{})}
}

func (s *Source) wait() {
	if s.armed.CompareAndSwap(true, false) {
		close(s.blocked)
		<-s.goOn
	}
}

// BlockIn runs read, which reads from s, in a goroutine, and returns once it is
// waiting inside s. The channel is closed when read returns.
func (s *Source) BlockIn(read func()) <-chan struct{} {
	s.armed.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		read()
	}()
	select {
	case <-s.blocked:
	case <-done:
		panic("closetest: the source was not read again")
	}
	return done
}

// LetGo lets the waiting read go on.
func (s *Source) LetGo() { close(s.goOn) }

// Read implements io.Reader.
func (s *Source) Read(p []byte) (int, error) {
	s.wait()
	return s.r.Read(p)
}

// ReadAt implements io.ReaderAt.
func (s *Source) ReadAt(p []byte, off int64) (int, error) {
	s.wait()
	return s.r.ReadAt(p, off)
}

// Data returns n bytes that compress to about half, different for each seed.
func Data(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	for i := range b {
		b[i] = "abcdefghijklmnop"[r.Intn(16)]
	}
	return b
}

// Case is a reader to be closed and the others that must not notice.
type Case struct {
	// Open returns a reader of First over src.
	Open  func(src *Source) io.ReadCloser
	Input []byte // of src
	First []byte
	// Before is how much is read before the source blocks.
	Before int
	// Other returns a new reader of Second.
	Other  func() io.ReadCloser
	Second []byte
}

// Run does both tests several times over, as a sync.Pool does not always hand
// out what was put into it last.
func Run(t *testing.T, c Case) {
	t.Helper()
	for range 4 {
		c.closeDuringRead(t)
		c.readDuringRead(t)
		if t.Failed() {
			return
		}
	}
	Race(t, func() io.ReadCloser { return c.Open(NewSource(c.Input)) })
}

type result struct {
	data     []byte
	err      error
	panicked any
}

// start reads c.Before bytes and then leaves a goroutine reading the rest,
// stopped inside the source.
func (c Case) start(t *testing.T) (*Source, io.ReadCloser, <-chan result) {
	t.Helper()
	src := NewSource(c.Input)
	r := c.Open(src)
	head := make([]byte, c.Before)
	if _, err := io.ReadFull(r, head); err != nil {
		t.Fatal(err)
	}
	src.armed.Store(true)
	done := make(chan result, 1)
	go func() {
		res := result{data: head}
		defer func() {
			res.panicked = recover()
			done <- res
		}()
		var b bytes.Buffer
		_, res.err = io.Copy(&b, r)
		res.data = append(res.data, b.Bytes()...)
	}()
	select {
	case <-src.blocked:
	case res := <-done:
		t.Fatalf("the source was not read again: %v %v", res.err, res.panicked)
	}
	return src, r, done
}

func (c Case) closeDuringRead(t *testing.T) {
	t.Helper()
	src, r, done := c.start(t)
	// Neither waits for the Read, which cannot return yet.
	for range 2 {
		if err := r.Close(); err != nil {
			t.Errorf("Close during Read: %v", err)
		}
	}
	// Two more readers, to see that nothing is handed out twice.
	others := []io.ReadCloser{c.Other(), c.Other()}
	got := make([][]byte, len(others))
	part := func(n int) {
		for i, o := range others {
			b := make([]byte, n)
			k, err := io.ReadFull(o, b)
			got[i] = append(got[i], b[:k]...)
			if err != nil {
				t.Errorf("reader %d: %v", i, err)
			}
		}
	}
	part(len(c.Second) / 4)
	close(src.goOn)
	if res := <-done; res.panicked != nil {
		t.Errorf("the pending Read panicked: %v", res.panicked)
	}
	part(len(c.Second) / 4)
	for i, o := range others {
		rest, err := io.ReadAll(o)
		if got[i] = append(got[i], rest...); err != nil || !bytes.Equal(got[i], c.Second) {
			t.Errorf("reader %d was damaged: %d of %d bytes, %v", i, len(got[i]), len(c.Second), err)
		}
		o.Close()
	}

	Closed(t, r)
}

// A second Read is refused and leaves the first one whole.
func (c Case) readDuringRead(t *testing.T) {
	t.Helper()
	src, r, done := c.start(t)
	if n, err := r.Read(make([]byte, 100)); n != 0 || err == nil {
		t.Errorf("a second Read gave %d bytes and %v", n, err)
	}
	close(src.goOn)
	res := <-done
	if res.panicked != nil || res.err != nil || !bytes.Equal(res.data, c.First) {
		t.Errorf("the first Read: %d of %d bytes, %v, %v", len(res.data), len(c.First), res.err, res.panicked)
	}
	r.Close()
}

// Race closes a reader while another goroutine reads it, with nothing to order
// the two, so that the race detector sees what they share.
func Race(t *testing.T, open func() io.ReadCloser) {
	t.Helper()
	for range 8 {
		r := open()
		done := make(chan any, 1)
		go func() {
			defer func() { done <- recover() }()
			var b [512]byte
			for {
				if _, err := r.Read(b[:]); err != nil {
					return
				}
			}
		}()
		for range 2 {
			if err := r.Close(); err != nil {
				t.Errorf("Close during Read: %v", err)
			}
		}
		if p := <-done; p != nil {
			t.Errorf("Read panicked: %v", p)
		}
		if t.Failed() {
			return
		}
	}
}

// Closed checks a reader that has been closed: everything that reads fails with
// an error matching fs.ErrClosed, and closing again does nothing.
func Closed(t *testing.T, r io.ReadCloser) {
	t.Helper()
	check := func(call string, n int64, err error) {
		t.Helper()
		if n != 0 || !errors.Is(err, fs.ErrClosed) {
			t.Errorf("%s after Close: %d, %v", call, n, err)
		}
	}
	for range 2 {
		n, err := r.Read(make([]byte, 100))
		check("Read", int64(n), err)
		if w, ok := r.(io.WriterTo); ok {
			n, err := w.WriteTo(io.Discard)
			check("WriteTo", n, err)
		}
		if a, ok := r.(io.ReaderAt); ok {
			n, err := a.ReadAt(make([]byte, 1), 0)
			check("ReadAt", int64(n), err)
		}
		if s, ok := r.(io.Seeker); ok {
			n, err := s.Seek(0, io.SeekStart)
			check("Seek", n, err)
		}
		if x, ok := r.(interface{ Next() error }); ok {
			check("Next", 0, x.Next())
		}
		if err := r.Close(); err != nil {
			t.Errorf("Close again: %v", err)
		}
	}
}
