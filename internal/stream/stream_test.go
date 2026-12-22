package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/internal/core"
)

type onlyReader struct{ io.Reader }

const input = "0123456789"

// sources returns the input as something that seeks and as something that does
// not, both with two bytes already read.
func sources() map[string]*Source {
	seekable := bytes.NewReader([]byte("xx" + input))
	seekable.Seek(2, io.SeekStart)
	a := New(seekable, "test")
	b := New(onlyReader{iotest.OneByteReader(strings.NewReader(input))}, "test")
	return map[string]*Source{"seekable": &a, "sequential": &b}
}

func TestSource(t *testing.T) {
	ctx := context.Background()
	for name, s := range sources() {
		if err := errors.Join(s.Start(), s.Start()); err != nil {
			t.Fatal(name, err)
		}
		if ra, size := s.At(); (ra != nil) != (name == "seekable") || ra != nil && size != 10 {
			t.Errorf("%s: At() = %v, %d", name, ra, size)
		}
		p := make([]byte, 2)
		if err := s.ReadFull(p, "", "two bytes"); err != nil || string(p) != "01" || s.Pos() != 2 {
			t.Errorf("%s: ReadFull = %q, %v", name, p, err)
		}
		if err := s.SkipTo(ctx, 5, ""); err != nil {
			t.Error(name, err)
		}
		if got, err := s.ReadData(ctx, 3, "", "data"); err != nil || string(got) != "567" {
			t.Errorf("%s: ReadData = %q, %v", name, got, err)
		}
		// Padding may run into the end of the input; data may not.
		if err := s.SkipPadding(3); err != nil || s.Pos() != 10 {
			t.Errorf("%s: SkipPadding = %v at %d", name, err, s.Pos())
		}
		if n, err := s.Fill(p); n != 0 || err != nil {
			t.Errorf("%s: Fill at the end = %d, %v", name, n, err)
		}
		for _, err := range []error{
			s.ReadFull(p, "", "more"),
			s.SkipTo(ctx, 11, ""),
			func() error { _, err := s.ReadData(ctx, 1<<62, "", "much more"); return err }(),
		} {
			if !errors.Is(err, core.ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

func TestContent(t *testing.T) {
	ctx := context.Background()
	sum := uint32('2' + '3' + '4')
	for name, s := range sources() {
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		if err := s.SkipTo(ctx, 2, ""); err != nil {
			t.Fatal(err)
		}
		s.SetCurrent(2)
		c := Content{Off: 2, Size: 3, Sum: &sum}
		rc, err := s.Open(ctx, c)
		if err != nil {
			t.Fatal(name, err)
		}
		if got, err := io.ReadAll(rc); err != nil || string(got) != "234" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		again, err := s.Open(ctx, c)
		if name == "sequential" {
			if !errors.Is(err, core.ErrUnsupported) {
				t.Errorf("%s: a second Open = %v", name, err)
			}
		} else {
			if got, err := Append([]byte("-"), again, 3); err != nil || string(got) != "-234" {
				t.Errorf("%s: Append = %q, %v", name, got, err)
			}
			seeker := again.(io.Seeker)
			for _, step := range []struct {
				off    int64
				whence int
				want   string
			}{{1, io.SeekStart, "34"}, {-1, io.SeekEnd, "4"}, {-2, io.SeekCurrent, "34"}, {9, io.SeekStart, ""}} {
				if _, err := seeker.Seek(step.off, step.whence); err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(again); err != nil || string(got) != step.want {
					t.Errorf("after Seek(%d, %d): %q, %v", step.off, step.whence, got, err)
				}
			}
			if _, err := seeker.Seek(-1, io.SeekStart); err == nil {
				t.Error("seek before the start")
			}
		}
		rc.Close()
		if _, err := rc.Read(make([]byte, 1)); err == nil {
			t.Error(name, "read after Close")
		}
	}
}

func TestContentWrongSumAndShort(t *testing.T) {
	ctx := context.Background()
	wrong := uint32(1)
	for name, s := range sources() {
		s.Start()
		s.SetCurrent(0)
		rc, err := s.Open(ctx, Content{Off: 0, Size: 10, Sum: &wrong})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Append(nil, rc, 10); !errors.Is(err, core.ErrChecksum) || got != nil {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	for name, s := range sources() {
		s.Start()
		s.SetCurrent(0)
		rc, err := s.Open(ctx, Content{Off: 0, Size: 11})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(rc); !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, core.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNames(t *testing.T) {
	for _, c := range []struct{ raw, name string }{{"a", "a"}, {"\xc3\xbc", "ü"}, {"\xfc", "ü"}, {"a\xc3", "aÃ"}} {
		if got := DecodeName([]byte(c.raw)); got != c.name {
			t.Errorf("DecodeName(%q) = %q", c.raw, got)
		}
		if got := StoredName(c.name, []byte(c.raw)); string(got) != c.raw {
			t.Errorf("StoredName(%q, %q) = %q", c.name, c.raw, got)
		}
		if got := StoredName("new", []byte(c.raw)); string(got) != "new" {
			t.Errorf("a new name is stored as %q", got)
		}
	}
	if got := StoredName("", nil); len(got) != 0 {
		t.Errorf("StoredName of nothing = %q", got)
	}
}

type failing struct{ after int }

func (f *failing) Write(p []byte) (int, error) {
	n := min(len(p), f.after)
	f.after -= n
	return n, nil // short, without an error
}

func TestOutputAndCopy(t *testing.T) {
	o := Output{W: &failing{after: 10000}}
	if err := o.Zeros(20000); err != io.ErrShortWrite || o.Written != 10000 {
		t.Errorf("Zeros = %v after %d", err, o.Written)
	}
	if _, err := o.Write([]byte("x")); err != io.ErrShortWrite {
		t.Errorf("the error is not final: %v", err)
	}

	ctx := context.Background()
	var b bytes.Buffer
	if err := Copy(ctx, &b, iotest.DataErrReader(strings.NewReader(input)), 10); err != nil || b.String() != input {
		t.Errorf("Copy = %q, %v", b.String(), err)
	}
	if err := Copy(ctx, io.Discard, strings.NewReader(input), 11); err != io.ErrUnexpectedEOF {
		t.Errorf("Copy of too little = %v", err)
	}
	if err := Copy(ctx, io.Discard, iotest.ErrReader(core.ErrLimit), 1); err != core.ErrLimit {
		t.Errorf("Copy from a failing reader = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Copy(cancelled, io.Discard, strings.NewReader(input), 10); err != context.Canceled {
		t.Errorf("cancelled Copy = %v", err)
	}
}

func TestSpool(t *testing.T) {
	ctx := context.Background()
	data := bytes.Repeat([]byte("0123456"), 500_000)
	f, err := os.CreateTemp(t.TempDir(), "spool")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString("kept")
	var inMemory, inFile Spool
	if err := inFile.SetFile(f); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Spool{&inMemory, &inFile} {
		for rest := data; len(rest) > 0; {
			n := min(len(rest), 12345)
			if _, err := s.Write(rest[:n]); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
		var out bytes.Buffer
		if err := s.CopyTo(ctx, &out); err != nil || s.Len() != int64(len(data)) || !bytes.Equal(out.Bytes(), data) {
			t.Errorf("CopyTo: %d of %d bytes, %v", out.Len(), s.Len(), err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.CopyTo(cancelled, io.Discard); err != context.Canceled {
			t.Errorf("cancelled CopyTo = %v", err)
		}
	}
}
