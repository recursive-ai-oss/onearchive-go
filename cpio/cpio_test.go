package cpio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

var forms = []Format{FormatNewc, FormatCRC, FormatODC}

func write(t testing.TB, f Format, add func(w *Writer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	w := NewWriter(&b, WithFormat(f))
	if err := add(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// onlyReader hides everything but Read.
type onlyReader struct{ io.Reader }

func TestRoundTrip(t *testing.T) {
	when := time.Unix(1700000000, 0).UTC()
	for _, f := range forms {
		data := write(t, f, func(w *Writer) error {
			return errors.Join(
				w.Add(&Header{Name: "d/"}, nil),
				w.Add(&Header{Name: "d/f", Modified: when, UID: 7, GID: 8}, []byte("hello\n")),
				w.Add(&Header{Name: "s", Type: TypeSymlink, Linkname: "d/f"}, nil),
				w.AddFrom(&Header{Name: "seek", Size: 3}, strings.NewReader("abcdef")),
				w.AddFrom(&Header{Name: "pipe", Size: 3}, onlyReader{strings.NewReader("abcdef")}),
				w.Add(&Header{Name: "c", Type: TypeChar, DevMajor: 4, DevMinor: 64}, nil))
		})
		for _, src := range []io.Reader{bytes.NewReader(data), onlyReader{bytes.NewReader(data)}} {
			var got []string
			r := NewReader(src)
			for e, err := range r.Entries() {
				if err != nil {
					t.Fatal(f, err)
				}
				content, err := e.Append(nil)
				if err != nil {
					t.Fatal(f, err)
				}
				got = append(got, e.Name+"="+string(content)+e.Linkname)
				if e.Name == "d/f" && (!e.Modified.Equal(when) || e.UID != 7 || e.GID != 8) {
					t.Errorf("%v: header %+v", f, e.Header)
				}
				if e.Name == "c" && (e.DevMajor != 4 || e.DevMinor != 64) {
					t.Errorf("%v: device %d,%d", f, e.DevMajor, e.DevMinor)
				}
			}
			want := []string{"d=", "d/f=hello\n", "s=d/f", "seek=abc", "pipe=abc", "c="}
			if !slices.Equal(got, want) || r.Format() != f {
				t.Errorf("%v: got %q as %v", f, got, r.Format())
			}
		}
	}
}

func TestWriterRefuses(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b, WithFormat(FormatODC))
	for _, c := range []struct {
		h    Header
		want error
	}{
		{Header{Name: "TRAILER!!!"}, ErrHeader},
		{Header{Name: "TRAILER!!!/", Type: TypeDir}, ErrHeader},
		{Header{Name: ""}, ErrHeader},
		{Header{Name: "a\x00b"}, ErrHeader},
		{Header{Name: "f", UID: 1 << 18}, ErrHeader},
		{Header{Name: "f", Modified: time.Unix(-1, 0)}, ErrHeader},
		{Header{Name: "f", Type: TypeLink}, ErrUnsupported},
		{Header{Name: "f", Type: TypeSocket}, ErrUnsupported},
	} {
		if err := w.Add(&c.h, nil); !errors.Is(err, c.want) {
			t.Errorf("%q: %v", c.h.Name, err)
		}
	}
	if b.Len() != 0 {
		t.Errorf("refused headers wrote %d bytes", b.Len())
	}
	// The Writer is still usable.
	if err := errors.Join(w.Add(&Header{Name: "ok"}, nil), w.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestShortEntry(t *testing.T) {
	for _, f := range forms {
		w := NewWriter(io.Discard, WithFormat(f))
		e, err := w.Create(&Header{Name: "f", Size: 2})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := e.Write([]byte("abc")); n != 2 || err != ErrWriteTooLong {
			t.Errorf("Write = %d, %v", n, err)
		}
		e, _ = w.Create(&Header{Name: "g", Size: 2})
		if err := e.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Close = %v", err)
		}
		if err := w.Close(); err == nil {
			t.Error("closed an archive with a short entry")
		}
	}
}

// changing gives other bytes on each pass.
type changing struct {
	*strings.Reader
}

func (c *changing) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		c.Reader = strings.NewReader("xyz")
	}
	return c.Reader.Seek(off, whence)
}

func TestContentChangedBetweenPasses(t *testing.T) {
	w := NewWriter(io.Discard, WithFormat(FormatCRC))
	err := w.AddFrom(&Header{Name: "f", Size: 3}, &changing{Reader: strings.NewReader("abc")})
	if err == nil || w.Close() == nil {
		t.Fatalf("AddFrom = %v", err)
	}
}

func TestChecksum(t *testing.T) {
	data := write(t, FormatCRC, func(w *Writer) error { return w.Add(&Header{Name: "f"}, []byte("hello")) })
	data[bytes.Index(data, []byte("hello"))]++
	for _, src := range []io.Reader{bytes.NewReader(data), onlyReader{bytes.NewReader(data)}} {
		e, err := NewReader(src).Next()
		if err != nil {
			t.Fatal(err)
		}
		// Append reads exactly the size, and must still report the sum.
		if got, err := e.Append(nil); !errors.Is(err, ErrChecksum) || got != nil {
			t.Errorf("Append = %q, %v", got, err)
		}
	}
	e, _ := OpenBytes(data, WithoutChecksum()).Next()
	if got, err := e.Append(nil); err != nil || string(got) != "iello" {
		t.Errorf("Append = %q, %v", got, err)
	}
}

func TestLinkContent(t *testing.T) {
	data := write(t, FormatNewc, func(w *Writer) error {
		return errors.Join(
			w.Add(&Header{Name: "a", Inode: 9, NLink: 2}, nil),
			w.Add(&Header{Name: "b", Inode: 9, NLink: 2}, []byte("shared")))
	})
	for _, c := range []struct {
		r    *Reader
		want string
	}{
		{OpenBytes(data), "shared"},
		{OpenBytes(data, WithoutLinkContent()), ""},
		{NewReader(onlyReader{bytes.NewReader(data)}), ""},
	} {
		e, err := c.r.Next()
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.Append(nil)
		if err != nil || string(got) != c.want || !e.LinkStub || e.FromLaterLink != (c.want != "") {
			t.Errorf("%q, %v, %+v; want %q", got, err, e, c.want)
		}
	}
}

func TestRawNames(t *testing.T) {
	data := write(t, FormatNewc, func(w *Writer) error { return w.Add(&Header{Name: "n\xff"}, nil) })
	e, err := OpenBytes(data).Next()
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "nÿ" || string(e.RawName) != "n\xff" {
		t.Fatalf("name %q, raw %q", e.Name, e.RawName)
	}
	again := write(t, FormatNewc, func(w *Writer) error { return w.Add(&e.Header, nil) })
	if !bytes.Contains(again, []byte("n\xff\x00")) {
		t.Error("the stored bytes were not kept")
	}
	e.Name = "other"
	renamed := write(t, FormatNewc, func(w *Writer) error { return w.Add(&e.Header, nil) })
	if !bytes.Contains(renamed, []byte("other\x00")) {
		t.Error("a new name was not stored")
	}
}

func TestLimits(t *testing.T) {
	data := write(t, FormatNewc, func(w *Writer) error {
		return errors.Join(w.Add(&Header{Name: "d/abc"}, []byte("12345")), w.Add(&Header{Name: "g"}, []byte("1")))
	})
	for _, l := range []Limits{{MaxEntries: 1}, {MaxEntrySize: 4}, {MaxTotalSize: 5}, {MaxNameLength: 4}, {MaxNameDepth: 1}} {
		var err error
		for _, err = range OpenBytes(data, WithLimits(l)).Entries() {
		}
		if !errors.Is(err, ErrLimit) {
			t.Errorf("%+v: %v", l, err)
		}
	}
}

func TestSequentialContent(t *testing.T) {
	data := write(t, FormatNewc, func(w *Writer) error {
		return errors.Join(w.Add(&Header{Name: "f"}, []byte("12345")), w.Add(&Header{Name: "g"}, []byte("1")))
	})
	r := NewReader(onlyReader{bytes.NewReader(data)})
	first, _ := r.Next()
	rc, err := first.Open()
	if err != nil {
		t.Fatal(err)
	}
	rc.Read(make([]byte, 2))
	if _, err := first.Open(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("second Open = %v", err)
	}
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 2)); err == nil {
		t.Error("read after Next")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.NextContext(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("NextContext = %v", err)
	}
}

type closer struct {
	bytes.Buffer
	closed bool
}

func (c *closer) Close() error { c.closed = true; return nil }

func TestCloseLeavesTheCallersStream(t *testing.T) {
	var c closer
	w := NewWriter(&c)
	if err := errors.Join(w.Add(&Header{Name: "f"}, nil), w.Close()); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&c)
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || c.closed {
		t.Errorf("closed %v, %v", c.closed, err)
	}
}

func FuzzReader(f *testing.F) {
	for _, form := range forms {
		data := write(f, form, func(w *Writer) error {
			return errors.Join(
				w.Add(&Header{Name: "d/"}, nil),
				w.Add(&Header{Name: "a", Inode: 9, NLink: 2}, nil),
				w.Add(&Header{Name: "b", Inode: 9, NLink: 2}, []byte("shared")),
				w.Add(&Header{Name: "s", Type: TypeSymlink, Linkname: "a"}, nil))
		})
		f.Add(data)
		f.Add(data[:len(data)/3])
	}
	f.Add([]byte("070701" + strings.Repeat("F", 104)))
	f.Add([]byte{0xC7, 0x71, 0, 0, 0, 0, 0, 0})
	limits := Limits{MaxEntries: 100, MaxTotalSize: 1 << 16}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, src := range []io.Reader{bytes.NewReader(data), onlyReader{bytes.NewReader(data)}} {
			for e, err := range NewReader(src, WithLimits(limits)).Entries() {
				if err == nil {
					_, err = e.Append(nil)
				}
				if err != nil && !errors.Is(err, ErrFormat) && !errors.Is(err, ErrLimit) &&
					!errors.Is(err, ErrChecksum) && !errors.Is(err, ErrUnsupported) {
					t.Fatalf("untyped error: %v", err)
				}
				if err != nil {
					break
				}
			}
		}
	})
}
