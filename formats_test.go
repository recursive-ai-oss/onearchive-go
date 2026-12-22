package onearchive

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/zip"
)

func packBzip2(t testing.TB, data []byte) []byte {
	t.Helper()
	b, err := bzip2.Compress(nil, data, 9)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// linked is a cpio with a file of two names, stored as newc stores it, and an
// empty file of two names.
func linked(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	w := cpio.NewWriter(&b)
	for _, m := range []struct {
		h    cpio.Header
		data string
	}{
		{cpio.Header{Name: "first", Inode: 7, NLink: 2}, ""},
		{cpio.Header{Name: "empty1", Inode: 8, NLink: 2}, ""},
		{cpio.Header{Name: "empty2", Inode: 8, NLink: 2}, ""},
		{cpio.Header{Name: "second", Inode: 7, NLink: 2}, "shared"},
	} {
		if err := w.Add(&m.h, []byte(m.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestCpioHardLinks(t *testing.T) {
	data := linked(t)
	for name, data := range map[string][]byte{"seekable": data, "compressed": packBzip2(t, data)} {
		target, check := sandbox(t)
		if _, err := extract(t, data, target); err != nil {
			t.Fatal(name, err)
		}
		for file, want := range map[string]string{"first": "shared", "second": "shared", "empty1": "", "empty2": ""} {
			if got, err := os.ReadFile(filepath.Join(target, file)); err != nil || string(got) != want {
				t.Error(name, file, string(got), err)
			}
		}
		check()
	}
}

func TestMoreFormats(t *testing.T) {
	var c, a bytes.Buffer
	cw := cpio.NewWriter(&c)
	aw := ar.NewWriter(&a)
	if err := errors.Join(cw.Add(&cpio.Header{Name: "f"}, []byte("body")), cw.Close(),
		aw.Add(&ar.Header{Name: "f"}, []byte("body")), aw.Close()); err != nil {
		t.Fatal(err)
	}
	tarball := makeTar(t, file("f", "body"))
	for _, tc := range []struct {
		name   string
		data   []byte
		format Format
		comp   Compression
		entry  string
	}{
		{"", c.Bytes(), FormatCpio, NoCompression, "f"},
		{"", packBzip2(t, c.Bytes()), FormatCpio, BZip2, "f"},
		{"", a.Bytes(), FormatAr, NoCompression, "f"},
		{"x.tbz2", packBzip2(t, tarball), FormatTar, BZip2, "f"},
		{"f.bz2", packBzip2(t, []byte("body")), FormatSingle, BZip2, "f"},
		// First names of a tar that look like another format's magic.
		{"", makeTar(t, file("070701", "body")), FormatTar, NoCompression, "070701"},
		{"", makeTar(t, file("BZh9", "body")), FormatTar, NoCompression, "BZh9"},
	} {
		for _, stream := range []bool{false, true} {
			arc, err := OpenBytes(tc.data, WithFileName(tc.name))
			if stream {
				arc, err = NewStreamReader(struct{ io.Reader }{bytes.NewReader(tc.data)}, WithFileName(tc.name))
			}
			if err != nil {
				t.Fatal(tc.name, tc.format, err)
			}
			var names []string
			for e, err := range arc.Entries() {
				if err != nil {
					t.Fatal(tc.name, tc.format, err)
				}
				r, err := e.Open()
				if err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(r); err != nil || string(got) != "body" {
					t.Error(tc.name, tc.format, string(got), err)
				}
				names = append(names, e.Name)
			}
			if arc.Format() != tc.format || arc.Compression() != tc.comp || !slices.Equal(names, []string{tc.entry}) {
				t.Error(tc.name, arc.Format(), arc.Compression(), names)
			}
		}
	}
}

func TestZipRecovery(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := errors.Join(w.Add(&zip.Header{Name: "a"}, []byte("first")),
		w.Add(&zip.Header{Name: "b"}, bytes.Repeat([]byte("second"), 100)), w.Close()); err != nil {
		t.Fatal(err)
	}
	// Cut inside the second entry's data, the directory lost with it.
	cut := b.Bytes()[:bytes.LastIndex(b.Bytes(), []byte("PK\x03\x04"))+35]
	if _, err := OpenBytes(cut); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
	s, err := NewStreamReader(bytes.NewReader(cut), WithRecovery())
	if err != nil {
		t.Fatal(err)
	}
	streamed, streamedCheck := sandbox(t)
	if r, err := s.Extract(streamed); err != nil || r.Damaged != 1 || len(r.Damage) == 0 {
		t.Error(r, err)
	}
	if b, err := os.ReadFile(filepath.Join(streamed, "a")); err != nil || string(b) != "first" {
		t.Error(string(b), err)
	}
	streamedCheck()
	a, err := OpenBytes(cut, WithRecovery())
	if err != nil {
		t.Fatal(err)
	}
	target, check := sandbox(t)
	r, err := a.Extract(target, WithDamagedEntries(DamagedSkip))
	if err != nil || r.Extracted != 1 || !slices.Equal(r.DamagedNames, []string{"b"}) {
		t.Error(r, err)
	}
	check()
	// The default keeps what could be read.
	target, check = sandbox(t)
	r, err = a.Extract(target)
	if err != nil || r.Extracted != 2 || !slices.Equal(r.DamagedNames, []string{"b"}) {
		t.Error(r, err)
	}
	if b, err := os.ReadFile(filepath.Join(target, "b")); err != nil || len(b) == 0 || !bytes.HasPrefix(bytes.Repeat([]byte("second"), 100), b) {
		t.Error(string(b), err)
	}
	check()
}
