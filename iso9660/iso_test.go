package iso9660

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func write(t testing.TB, opts []WriterOption, add func(w *Writer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	w := NewWriter(&b, opts...)
	if err := add(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// list returns every entry as "name=content" or "name->target".
func list(t testing.TB, data []byte, opts ...ReaderOption) (got []string) {
	t.Helper()
	r, err := OpenBytes(data, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for e := range r.Entries() {
		content, err := e.Append(nil)
		if err != nil {
			t.Fatal(e.Name, err)
		}
		s := e.Name
		switch e.Type {
		case TypeDir:
			s += "/"
		case TypeSymlink:
			s += "->" + e.Linkname
		default:
			s += "=" + string(content)
		}
		got = append(got, s)
	}
	return got
}

// A tree of every kind of entry, with names and targets too long for a record.
func addTree(w *Writer) error {
	long := strings.Repeat("long name ", 60)
	target := strings.Repeat("c", 700) + "/" + strings.Repeat("segment/", 400) + "../."
	when := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	errs := []error{
		w.Add(&Header{Name: "dir/sub/file.txt", UnixMode: 0o600, UID: 5, GID: 6, Modified: when,
			Accessed: when.Add(time.Hour), Changed: when.Add(2 * time.Hour)}, []byte("hello")),
		w.Add(&Header{Name: "dir/" + long}, []byte("long")),
		w.Add(&Header{Name: "sl", Type: TypeSymlink, Linkname: "/" + target}, nil),
		w.Add(&Header{Name: "root", Type: TypeSymlink, Linkname: "/"}, nil),
		w.Add(&Header{Name: "hard", Type: TypeLink, Linkname: "dir/sub/file.txt"}, nil),
		w.Add(&Header{Name: "dev", Type: TypeBlock, DevMajor: 259, DevMinor: 70000}, nil),
		w.Add(&Header{Name: "empty"}, nil),
		w.Add(&Header{Name: "dir/", UnixMode: 0o700}, nil),
	}
	for i := range 90 {
		errs = append(errs, w.Add(&Header{Name: "many/" + strconv.Itoa(i) + strings.Repeat("y", i*3)}, []byte{byte(i)}))
	}
	return errors.Join(errs...)
}

func TestRoundTrip(t *testing.T) {
	long := strings.Repeat("long name ", 60)
	data := write(t, nil, addTree)
	r, err := OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]*Entry{}
	for e := range r.Entries() {
		entries[e.Name] = e
	}
	if len(entries) != 90+10 {
		t.Fatal(len(entries), "entries")
	}
	f := entries["dir/sub/file.txt"]
	when := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if f.UnixMode != 0o600 || f.UID != 5 || f.GID != 6 || !f.Modified.Equal(when) ||
		!f.Accessed.Equal(when.Add(time.Hour)) || !f.Changed.Equal(when.Add(2*time.Hour)) || f.RockRidge.Links != 2 {
		t.Errorf("file.txt: %+v", f.Header)
	}
	if h := entries["hard"]; !slices.Equal(h.Extents, f.Extents) || h.RockRidge.Serial != f.RockRidge.Serial {
		t.Error("the hard link does not share its file")
	}
	want := "/" + strings.Repeat("c", 700) + "/" + strings.Repeat("segment/", 400) + "../."
	if got := entries["sl"].Linkname; got != want {
		t.Errorf("target of %d bytes: %q", len(got), got)
	}
	if entries["root"].Linkname != "/" || entries["dir"].UnixMode != 0o700 {
		t.Error("root link or directory mode")
	}
	if d := entries["dev"]; d.DevMajor != 259 || d.DevMinor != 70000 || d.Type != TypeBlock {
		t.Errorf("device %d,%d", d.DevMajor, d.DevMinor)
	}
	if e := entries["dir/"+long]; e == nil {
		t.Error("the long name is missing")
	}

	// The same calls give the same bytes, held in a file or not.
	spool, err := os.CreateTemp(t.TempDir(), "spool")
	if err != nil {
		t.Fatal(err)
	}
	defer spool.Close()
	if !bytes.Equal(data, write(t, []WriterOption{WithSpool(spool)}, addTree)) {
		t.Error("the spool changes the image")
	}

	// The other trees hold the same files.
	for _, opts := range [][]ReaderOption{{WithTree(TreeJoliet)}, {WithoutRockRidge(), WithTree(TreePrimary)}} {
		if got := list(t, data, opts...); len(got) != len(entries) {
			t.Error(len(got), "entries")
		}
	}
}

func TestNameForms(t *testing.T) {
	names := []string{"same-name-1.text", "same-name-2.text", "Same Name.text", ".hidden", "no.ext.at.all",
		"ü*?.txt", strings.Repeat("\U0001F600", 40) + ".bin", strings.Repeat("e", 40) + "." + strings.Repeat("x", 40),
		"A", "a"}
	for level := 1; level <= 3; level++ {
		data := write(t, []WriterOption{WithLevel(level), WithRockRidge(false)}, func(w *Writer) error {
			var errs []error
			for _, n := range names {
				errs = append(errs, w.Add(&Header{Name: n}, []byte(n)))
			}
			errs = append(errs, w.Add(&Header{Name: "a.d/f"}, nil), w.Add(&Header{Name: "A_D", Type: TypeDir}, nil))
			return errors.Join(errs...)
		})
		for _, tree := range []Tree{TreePrimary, TreeJoliet} {
			seen := map[string]bool{}
			r, err := OpenBytes(data, WithTree(tree))
			if err != nil {
				t.Fatal(err)
			}
			for e := range r.Entries() {
				if seen[e.Name] {
					t.Errorf("level %d, %v: %q twice", level, tree, e.Name)
				}
				seen[e.Name] = true
			}
			if len(seen) != len(names)+3 {
				t.Errorf("level %d, %v: %d entries", level, tree, len(seen))
			}
		}
	}
}

func TestRawNamesKeptThroughARewrite(t *testing.T) {
	first := write(t, nil, func(w *Writer) error {
		return errors.Join(
			w.Add(&Header{Name: "dÿ", RawName: []byte("d\xff"), Type: TypeDir}, nil),
			// The same text, stored two ways, is two names.
			w.Add(&Header{Name: "dÿ/nÿ", RawName: []byte("d\xff/n\xff")}, []byte("1")),
			w.Add(&Header{Name: "dÿ/nÿ", RawName: []byte("d\xff/n\xc3\xbf")}, []byte("2")),
			w.Add(&Header{Name: "l", Type: TypeSymlink, Linkname: "dÿ/nÿ", RawLinkname: []byte("d\xff/n\xff")}, nil),
			// A parent given in decoded form is found.
			w.Add(&Header{Name: "dÿ/other"}, nil))
	})
	r, err := OpenBytes(first)
	if err != nil {
		t.Fatal(err)
	}
	var raws []string
	again := write(t, nil, func(w *Writer) error {
		for e := range r.Entries() {
			raws = append(raws, string(e.RawName)+string(e.RawLinkname))
			content, err := e.Append(nil)
			if err != nil {
				return err
			}
			if err := w.Add(&e.Header, content); err != nil {
				return err
			}
		}
		return nil
	})
	slices.Sort(raws)
	if want := []string{"d\xff", "d\xff/n\xc3\xbf", "d\xff/n\xff", "d\xff/other", "ld\xff/n\xff"}; !slices.Equal(raws, want) {
		t.Errorf("%q", raws)
	}
	if got, want := list(t, again), list(t, first); !slices.Equal(got, want) {
		t.Errorf("rewritten as %q, was %q", got, want)
	}
}

func TestWriterRefuses(t *testing.T) {
	w := NewWriter(io.Discard)
	if err := w.Add(&Header{Name: "f"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, h := range []Header{
		{Name: ""}, {Name: "/a"}, {Name: "a//b"}, {Name: ".."}, {Name: "a/../b"}, {Name: "./a"}, {Name: "a\x00"},
		{Name: "f"}, {Name: "f/g"}, {Name: "h", Type: TypeLink, Linkname: "nowhere"},
		{Name: "s", Type: TypeSymlink}, {Name: "u", UID: -1}, {Name: "t", Modified: time.Date(1800, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Name: "c", Type: TypeChar, DevMinor: 256}, {Name: "x", Type: 99},
	} {
		if err := w.Add(&h, nil); !errors.Is(err, ErrHeader) {
			t.Errorf("%q: %v", h.Name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, o := range []WriterOption{WithLevel(0), WithVolume(Volume{VolumeID: strings.Repeat("x", 33)})} {
		if err := NewWriter(io.Discard, o).Close(); !errors.Is(err, fs.ErrInvalid) {
			t.Error(err)
		}
	}
	plain := NewWriter(io.Discard, WithRockRidge(false))
	if err := plain.Add(&Header{Name: "s", Type: TypeSymlink, Linkname: "t"}, nil); !errors.Is(err, ErrUnsupported) {
		t.Error(err)
	}
}

func TestShortEntry(t *testing.T) {
	w := NewWriter(io.Discard)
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
		t.Error("closed an image with a short file")
	}
}

func TestLimits(t *testing.T) {
	data := write(t, nil, func(w *Writer) error {
		return errors.Join(
			w.Add(&Header{Name: "d/abc"}, []byte("12345")),
			w.Add(&Header{Name: "g"}, []byte("1")),
			w.Add(&Header{Name: strings.Repeat("n", 600)}, nil))
	})
	for name, o := range map[string]ReaderOption{
		"entries":      WithLimits(Limits{MaxEntries: 3}),
		"entry size":   WithLimits(Limits{MaxEntrySize: 4}),
		"total":        WithLimits(Limits{MaxTotalSize: 5}),
		"name length":  WithLimits(Limits{MaxNameLength: 100}),
		"name depth":   WithLimits(Limits{MaxNameDepth: 1}),
		"directory":    WithMaxDirectorySize(100),
		"system use":   WithMaxSystemUseSize(300),
		"continuation": WithMaxContinuationBytes(100),
	} {
		if _, err := OpenBytes(data, o); !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for i := 0; i < len(data)-sectorSize; i += 997 {
		if _, err := OpenBytes(data[:i]); !errors.Is(err, ErrFormat) {
			t.Fatalf("cut at %d: %v", i, err)
		}
	}
}

func TestContext(t *testing.T) {
	data := write(t, nil, addTree)
	ctx, cancel := context.WithCancel(context.Background())
	r, err := OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	var e *Entry
	for e = range r.Entries() {
		if e.Size > 1 {
			break
		}
	}
	rc, err := e.OpenContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := rc.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if _, err := NewReaderContext(ctx, bytes.NewReader(data), int64(len(data))); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if err := NewWriter(io.Discard).CloseContext(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

type closer struct {
	bytes.Buffer
	closed bool
}

func (c *closer) Close() error { c.closed = true; return nil }

type readerAtCloser struct {
	*bytes.Reader
	closed bool
}

func (c *readerAtCloser) Close() error { c.closed = true; return nil }

func TestCloseLeavesTheCallersStream(t *testing.T) {
	var out closer
	w := NewWriter(&out)
	if err := errors.Join(w.Add(&Header{Name: "f"}, nil), w.Close()); err != nil {
		t.Fatal(err)
	}
	in := &readerAtCloser{Reader: bytes.NewReader(out.Bytes())}
	r, err := NewReader(in, in.Size())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || in.closed || out.closed {
		t.Error("closed a caller's stream", err)
	}
}

func FuzzReader(f *testing.F) {
	seed := func(opts []WriterOption) {
		data := write(f, opts, func(w *Writer) error {
			return errors.Join(
				w.Add(&Header{Name: "d/" + strings.Repeat("n", 300)}, []byte("content")),
				w.Add(&Header{Name: "s", Type: TypeSymlink, Linkname: "d/" + strings.Repeat("t", 300)}, nil),
				w.Add(&Header{Name: "c", Type: TypeChar, DevMajor: 1}, nil))
		})
		f.Add(data[16*sectorSize:])
	}
	seed(nil)
	seed([]WriterOption{WithJoliet(false)})
	f.Fuzz(func(t *testing.T, tail []byte) {
		// The system area is never read, so inputs start behind it.
		data := append(make([]byte, 16*sectorSize), tail...)
		limits := WithLimits(Limits{MaxEntries: 100, MaxTotalSize: 1 << 16})
		for _, tree := range []Tree{TreeAuto, TreeJoliet} {
			r, err := OpenBytes(data, limits, WithTree(tree))
			if err == nil {
				for e := range r.Entries() {
					e.Path()
					if _, err = e.Append(nil); err != nil {
						break
					}
				}
			}
			if err != nil && !errors.Is(err, ErrFormat) && !errors.Is(err, ErrLimit) && !errors.Is(err, ErrUnsupported) {
				t.Fatalf("untyped error: %v", err)
			}
		}
	})
}
