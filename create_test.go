package onearchive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"time"
)

// listing gives "name=content" for every entry of an archive.
func listing(t testing.TB, data []byte, opts ...Option) []string {
	t.Helper()
	a, err := OpenBytes(data, opts...)
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for e, err := range a.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case TypeDir:
			list = append(list, e.Name+"/")
		case TypeSymlink:
			list = append(list, e.Name+"->"+e.Linkname)
		default:
			list = append(list, e.Name+"="+string(b))
		}
	}
	return list
}

func build(t testing.TB, add func(*Writer) error, opts ...CreateOption) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := NewWriter(&b, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(add(w), w.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestWriteAndRead(t *testing.T) {
	add := func(w *Writer) error {
		return errors.Join(w.Add(&Entry{Name: "a"}, []byte("first")),
			w.AddFrom(&Entry{Name: "b", Size: 6}, strings.NewReader("second")),
			w.AddFrom(&Entry{Name: "c"}, strings.NewReader("third")))
	}
	want := []string{"a=first", "b=second", "c=third"}
	for _, f := range []Format{FormatTar, FormatZip, FormatCpio, FormatAr, FormatISO, FormatCFB} {
		for _, c := range []Compression{NoCompression, Gzip, Bzip2, LZ4, Zstd, Brotli, LZMA, XZ, Lzip} {
			if f == FormatCFB && c != NoCompression {
				continue
			}
			data := build(t, add, WithFormat(f), WithCompression(c))
			if !bytes.Equal(data, build(t, add, WithFormat(f), WithCompression(c))) {
				t.Error(f, c, "not the same twice")
			}
			name := "x"
			if c == LZMA || c == Brotli {
				name = "x." + map[Compression]string{LZMA: "lzma", Brotli: "br"}[c] // known by name only
			}
			if got := listing(t, data, WithFileName(name)); !slices.Equal(got, want) {
				t.Error(f, c, got)
			}
		}
	}
	for _, c := range []Compression{Gzip, Bzip2, LZ4, Zstd, Brotli, LZMA, XZ, Lzip} {
		data := build(t, func(w *Writer) error { return w.Add(&Entry{Name: "dir/f.txt"}, []byte("alone")) },
			WithFormat(FormatSingle), WithCompression(c), WithLevel(2))
		entry := "data"
		if c == Gzip {
			entry = "f.txt"
		}
		if got := listing(t, data, WithCompression(c)); !slices.Equal(got, []string{entry + "=alone"}) {
			t.Error(c, got)
		}
	}
}

func TestWriterRefusals(t *testing.T) {
	for _, c := range [][]CreateOption{
		{WithFormat(FormatSingle)},
		{WithFormat(FormatCFB), WithCompression(Gzip)},
		{WithComment("x")},
		{WithCompression(Gzip), WithLevel(99)},
	} {
		if w, err := NewWriter(io.Discard, c...); err == nil {
			t.Error("accepted", w.Format(), w.Compression())
		}
	}
	for _, name := range []string{"a.xyz", "a.rar", "a.cab", "a.7z", "a.doc", "a.tar.foo", "a"} {
		if _, err := Create(filepath.Join(t.TempDir(), name)); !errors.Is(err, ErrUnsupported) {
			t.Error(name, err)
		}
	}
	for name, add := range map[string]func(*Writer) error{
		"short": func(w *Writer) error { return w.AddFrom(&Entry{Name: "a", Size: 9}, strings.NewReader("x")) },
		"long":  func(w *Writer) error { return w.AddFrom(&Entry{Name: "a", Size: 1}, strings.NewReader("xy")) },
		"read": func(w *Writer) error {
			return w.AddFrom(&Entry{Name: "a"}, iotest.ErrReader(io.ErrClosedPipe))
		},
	} {
		for _, f := range []Format{FormatTar, FormatZip} {
			w, err := NewWriter(io.Discard, WithFormat(f))
			if err != nil {
				t.Fatal(err)
			}
			err = add(w)
			if err == nil || w.Add(&Entry{Name: "b"}, nil) != err || w.Close() != err {
				t.Error(name, f, "the failure must stay:", err)
			}
		}
	}
}

// Whatever goes wrong, Create leaves the path as it was and nothing beside it.
func TestCreateIsAllOrNothing(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, fail := range map[string]func(*Writer){
		"discard": func(w *Writer) {},
		"missing": func(w *Writer) {
			if err := w.AddPath("no such file", ""); !errors.Is(err, fs.ErrNotExist) {
				t.Error(err)
			}
		},
		"cancel add": func(w *Writer) {
			if err := w.AddContext(cancelled, &Entry{Name: "b"}, nil); !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		},
		"cancel close": func(w *Writer) {
			if err := w.CloseContext(cancelled); !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		},
	} {
		for _, opts := range [][]CreateOption{nil, {WithNormalized(time.Time{})}} {
			dir := t.TempDir()
			path := filepath.Join(dir, "out.tar.gz")
			if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			w, err := Create(path, opts...)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Add(&Entry{Name: "a"}, make([]byte, 1<<20)); err != nil {
				t.Fatal(err)
			}
			fail(w)
			if err := w.Discard(); err != nil {
				t.Error(name, err)
			}
			if err := w.Close(); err == nil {
				t.Error(name, "Close after giving up")
			}
			left, _ := os.ReadDir(dir)
			if b, _ := os.ReadFile(path); string(b) != "old" || len(left) != 1 {
				t.Error(name, len(left), len(b))
			}
		}
	}
}

func TestAddPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links and Unix permissions")
	}
	root := t.TempDir()
	top := filepath.Join(root, "top")
	if err := errors.Join(os.MkdirAll(filepath.Join(top, "d"), 0o755),
		os.WriteFile(filepath.Join(top, "d", "f"), []byte("data"), 0o600),
		os.Symlink("d/f", filepath.Join(top, "l")),
		os.Symlink("d", filepath.Join(top, "m"))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		opts []CreateOption
		want []string
	}{
		{"", nil, []string{"top/", "top/d/", "top/d/f=data", "top/l->d/f", "top/m->d"}},
		{".", nil, []string{"d/", "d/f=data", "l->d/f", "m->d"}},
		{"n/", []CreateOption{WithFollowSymlinks()},
			[]string{"n/", "n/d/", "n/d/f=data", "n/l=data", "n/m/", "n/m/f=data"}},
	} {
		// The archive is made inside the tree and leaves itself out.
		path := filepath.Join(top, "out.tar")
		w, err := Create(path, c.opts...)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(w.AddPath(top, c.name), w.Close()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := listing(t, data); !slices.Equal(got, c.want) {
			t.Error(c.name, got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("..", filepath.Join(top, "d", "up")); err != nil {
		t.Fatal(err)
	}
	for _, add := range []func(*Writer) error{
		func(w *Writer) error { return w.AddPath(top, "") },
		func(w *Writer) error { return w.AddFS(os.DirFS(top)) },
	} {
		w, err := NewWriter(io.Discard, WithFollowSymlinks())
		if err != nil {
			t.Fatal(err)
		}
		if err := add(w); err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Error(err)
		}
	}
}

func TestNormalized(t *testing.T) {
	one := fstest.MapFS{"b/x": {Data: []byte("x"), Mode: 0o700, ModTime: time.Unix(5, 0)}, "a": {Data: []byte("a")}}
	first := build(t, func(w *Writer) error { return w.AddFS(one) }, WithNormalized(time.Time{}))
	second := build(t, func(w *Writer) error {
		return errors.Join(
			w.AddFrom(&Entry{Name: "b/x", Mode: 0o755, UID: 7}, strings.NewReader("x")),
			w.Add(&Entry{Name: "b", Type: TypeDir, Mode: 0o700, Modified: time.Unix(9, 0)}, nil),
			w.Add(&Entry{Name: "a", Uname: "u"}, []byte("a")))
	}, WithNormalized(time.Time{}))
	if !bytes.Equal(first, second) {
		t.Error("not the same:", listing(t, first), listing(t, second))
	}
}

type closeCounter struct {
	bytes.Buffer
	n int
}

func (c *closeCounter) Close() error { c.n++; return nil }

func TestCloseLeavesCallersWriterOpen(t *testing.T) {
	var out closeCounter
	w, err := NewWriter(&out, WithCompression(Gzip))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil || out.n != 0 {
		t.Error(err, out.n)
	}
	if err := w.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Error(err)
	}
	if err := w.Add(&Entry{Name: "a"}, nil); !errors.Is(err, fs.ErrClosed) {
		t.Error(err)
	}
}

func TestDetect(t *testing.T) {
	for name, want := range map[string]struct {
		f Format
		c Compression
	}{
		"a.tar": {FormatTar, NoCompression}, "d/A.TAR.GZ": {FormatTar, Gzip}, "a.tbz2": {FormatTar, Bzip2},
		"a.deb": {FormatAr, NoCompression}, "a.txt.br": {FormatSingle, Brotli}, "a.lzma": {FormatSingle, LZMA},
		"Makefile": {FormatUnknown, NoCompression}, "a.txz": {FormatTar, XZ}, "a.tar.lz": {FormatTar, Lzip},
	} {
		if f, c := DetectName(name); f != want.f || c != want.c {
			t.Error(name, f, c)
		}
	}
	if f, c := Detect(makeTar(t, file("a", ""))); f != FormatTar || c != NoCompression {
		t.Error(f, c)
	}
	if f, c := Detect([]byte{0x1f, 0x8b}); f != FormatUnknown || c != Gzip {
		t.Error(f, c)
	}
}

// A compound file from a stream is held in memory, within MaxTotalSize.
func TestCompoundFileFromStream(t *testing.T) {
	data := build(t, func(w *Writer) error { return w.Add(&Entry{Name: "a"}, []byte("x")) }, WithFormat(FormatCFB))
	open := func(max int64) error {
		_, err := NewStreamReader(bytes.NewReader(data), WithLimits(Limits{MaxTotalSize: max}))
		return err
	}
	if err := open(int64(len(data))); err != nil {
		t.Error(err)
	}
	if err := open(int64(len(data)) - 1); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
}

// Formats read by offset are held in memory when they come from a stream.
func TestHeldFormats(t *testing.T) {
	for _, f := range []Format{FormatISO, FormatCFB} {
		data := build(t, func(w *Writer) error { return w.Add(&Entry{Name: "a"}, []byte("x")) }, WithFormat(f))
		a, err := NewStreamReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(f, err)
		}
		target, check := sandbox(t)
		if r, err := a.Extract(target); err != nil || r.Extracted != 1 || a.RandomAccess() {
			t.Error(f, r, err)
		}
		check()
	}
}

func smallISO(t testing.TB) []byte {
	return build(t, func(w *Writer) error { return w.Add(&Entry{Name: "d/f"}, []byte("body")) }, WithFormat(FormatISO))
}

// Damage past the start of a compressed archive is met when it is reached, not
// at opening.
func TestCutCompressedTar(t *testing.T) {
	noise := make([]byte, 20000)
	rand.New(rand.NewSource(1)).Read(noise)
	data := build(t, func(w *Writer) error {
		return errors.Join(w.Add(&Entry{Name: "first"}, []byte("one")), w.Add(&Entry{Name: "second"}, noise))
	}, WithCompression(Gzip))
	target, check := sandbox(t)
	if _, err := extract(t, data[:len(data)/2], target); !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
	if b, err := os.ReadFile(filepath.Join(target, "first")); err != nil || string(b) != "one" {
		t.Error(string(b), err)
	}
	check()
}
