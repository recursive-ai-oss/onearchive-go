package onearchive

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
)

// describe lists an archive with everything its format records about each
// entry, leaving out only where things lie in the file.
func describe(t *testing.T, data []byte, opts ...Option) string {
	t.Helper()
	a, err := OpenBytes(data, opts...)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%v comment=%q\n", a.Format(), a.Comment())
	if a.root != nil {
		fmt.Fprintf(&out, "root %+v\n", a.root.Metadata())
	}
	if v := a.volume; v != nil {
		fmt.Fprintf(&out, "volume %q %q %q %q %v %v\n", v.VolumeID, v.SystemID, v.PublisherID, v.ApplicationID, v.Created, v.Modified)
	}
	for e, err := range a.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		var h any
		switch s := e.Sys().(type) {
		case *tar.Entry:
			// The global records in force are part of what the entry says.
			x := s.Header
			x.PaxRecords = map[string]string{}
			for k, v := range e.globals {
				x.PaxRecords[k] = v
			}
			for k, v := range s.PaxRecords {
				x.PaxRecords[k] = v
			}
			h = x
		case *zip.Entry:
			x := s.Header
			x.ReaderVersion = 0 // raised to what the entry needs
			h = x
		case *cpio.Entry:
			x := s.Header
			h = x
		case *ar.Entry:
			h = s.Header
		case *iso9660.Entry:
			x := s.Header
			if s.RockRidge != nil && !e.IsDir() { // directory counts are computed
				fmt.Fprintf(&out, "links=%d ", s.RockRidge.Links)
			}
			h = x
		case *sevenzip.Entry:
			h = s.Header
		case *cfb.Entry:
			h = fmt.Sprintf("%q %v %d %+v", s.RawName, s.Type, s.Size, s.Metadata())
		}
		var content []byte
		if e.Type == TypeFile {
			rc, err := e.Open()
			if err == nil {
				content, err = io.ReadAll(rc)
				rc.Close()
			}
			if err != nil && !errors.Is(err, ErrPassword) {
				t.Fatal(e.Name, err)
			}
		}
		fmt.Fprintf(&out, "%q %v %+v %q\n", e.Name, e.Type, h, content)
	}
	return out.String()
}

// copyAll copies every entry of an archive into a new one of its format.
func copyAll(t *testing.T, data []byte, open []Option, opts ...CreateOption) []byte {
	t.Helper()
	a, err := OpenBytes(data, open...)
	if err != nil {
		t.Fatal(err)
	}
	var out seekBuffer
	w, err := NewWriter(&out, append([]CreateOption{WithFormat(a.Format())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Copy(e); err != nil {
			t.Fatal(e.Name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.b
}

type seekBuffer struct {
	b   []byte
	off int
}

func (s *seekBuffer) Write(p []byte) (int, error) {
	if n := s.off + len(p); n > len(s.b) {
		s.b = append(s.b, make([]byte, n-len(s.b))...)
	}
	s.off += copy(s.b[s.off:], p)
	return len(p), nil
}

func (s *seekBuffer) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += int64(s.off)
	case io.SeekEnd:
		offset += int64(len(s.b))
	}
	s.off = int(offset)
	return offset, nil
}

var (
	stampA = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	stampB = time.Date(2011, 12, 13, 14, 15, 16, 0, time.UTC)
)

func must(t *testing.T, err ...error) {
	t.Helper()
	if e := errors.Join(err...); e != nil {
		t.Fatal(e)
	}
}

// richArchives holds, for each format that is written, what only that format
// records.
func richArchives(t *testing.T) map[string][]byte {
	out := map[string][]byte{}
	var b seekBuffer
	done := func(name string) { out[name], b = b.b, seekBuffer{} }

	tw := tar.NewWriter(&b)
	must(t, tw.WriteGlobal(map[string]string{"comment": "from a commit", "SCHILY.xattr.user.all": "1"}),
		tw.Add(&tar.Header{Name: "d/", Modified: stampA, Uname: "u", UID: 7}, nil),
		tw.Add(&tar.Header{Name: "d/x", Modified: stampB.Add(5), Accessed: stampA, UnixMode: 0o4751,
			PaxRecords: map[string]string{"SCHILY.xattr.user.k": "v"}}, []byte("xattr")),
		tw.WriteGlobal(map[string]string{"comment": "", "other": "2"}),
		tw.Add(&tar.Header{Name: "l", Type: tar.TypeSymlink, Linkname: "d/x", Modified: stampA}, nil),
		tw.Add(&tar.Header{Name: "h", Type: tar.TypeLink, Linkname: "d/x", Modified: stampA}, nil),
		tw.Close())
	done("tar")

	zw := zip.NewWriter(&b)
	symlink := &zip.Header{Name: "link", Modified: stampA}
	symlink.SetMode(fs.ModeSymlink | 0o777)
	must(t, zw.SetComment("about this zip"),
		zw.Add(&zip.Header{Name: "z", Method: zip.Zstd, Comment: "entry", Modified: stampA,
			Extra: []byte{0xfe, 0xca, 2, 0, 'h', 'i'}}, bytes.Repeat([]byte("zstd "), 99)),
		zw.Add(&zip.Header{Name: "d/", Modified: stampB}, nil), zw.Add(symlink, []byte("z")),
		zw.Add(&zip.Header{Name: "b", Method: zip.BZip2, Modified: stampB}, []byte("bzip2")),
		zw.Close())
	done("zip")

	cw := cfb.NewWriter(&b)
	meta := cfb.Metadata{CLSID: cfb.CLSID{1, 2, 3}, StateBits: 5, Created: stampA, Modified: stampB}
	must(t, cw.Root().SetMetadata(cfb.Metadata{CLSID: cfb.CLSID{9}, StateBits: 1, Modified: stampA}))
	s, err := cw.Root().CreateStorage("Store", meta)
	must(t, err)
	_, err = s.CreateStorage("empty", cfb.Metadata{CLSID: cfb.CLSID{4}})
	must(t, err, s.Add("\x05Summary", []byte("props")), cw.Root().Add("big", make([]byte, 5000)), cw.Close())
	done("cfb")

	pw := cpio.NewWriter(&b)
	linked := func(name string) *cpio.Header {
		return &cpio.Header{Name: name, Inode: 9, NLink: 3, Modified: stampA, UnixMode: 0o640}
	}
	must(t, pw.Add(linked("one"), nil), pw.Add(&cpio.Header{Name: "between", Inode: 2, Modified: stampB}, []byte("b")),
		pw.Add(linked("two"), nil), pw.Add(linked("three"), []byte("shared")), pw.Close())
	done("cpio")

	sw := sevenzip.NewWriter(&b)
	must(t, sw.Add(&sevenzip.Header{Name: "f", Modified: stampA, Created: stampB, Accessed: stampB,
		Attributes: 0x23, HasAttributes: true}, []byte("hidden, read-only")),
		sw.Add(&sevenzip.Header{Name: "d", Type: sevenzip.TypeDir, Modified: stampA, UnixMode: 0o700, HasMode: true}, nil),
		sw.Add(&sevenzip.Header{Name: "s", Type: sevenzip.TypeSymlink, Linkname: "f", Modified: stampA}, nil),
		sw.Close())
	done("7z")

	iw := iso9660.NewWriter(&b, iso9660.WithVolume(iso9660.Volume{VolumeID: "LABEL", PublisherID: "me", Created: stampA}))
	must(t, iw.Add(&iso9660.Header{Name: "d", Type: iso9660.TypeDir, Modified: stampA}, nil),
		iw.Add(&iso9660.Header{Name: "d/first", UnixMode: 0o750, UID: 3, Modified: stampB, Accessed: stampA}, []byte("linked")),
		iw.Add(&iso9660.Header{Name: "second", Type: iso9660.TypeLink, Linkname: "d/first"}, nil),
		iw.Add(&iso9660.Header{Name: "sym", Type: iso9660.TypeSymlink, Linkname: "d/first", Modified: stampA}, nil),
		iw.Close())
	done("iso")

	aw := ar.NewWriter(&b)
	must(t, aw.Add(&ar.Header{Name: "a-rather-long-member-name.o", UnixMode: 0o600, UID: 1, GID: 2, Modified: stampA}, []byte("obj")),
		aw.Close())
	done("ar")
	return out
}

func TestCopyKeepsEverything(t *testing.T) {
	for name, data := range richArchives(t) {
		want := describe(t, data)
		copied := copyAll(t, data, nil)
		if got := describe(t, copied); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
		if again := copyAll(t, data, nil); !bytes.Equal(again, copied) {
			t.Error(name, "not the same twice")
		}
		// Without the random access that Open gives.
		if name != "tar" && name != "cpio" && name != "ar" {
			continue
		}
		z := build(t, func(w *Writer) error {
			return w.Add(&Entry{Name: "x"}, data)
		}, WithFormat(FormatSingle), WithCompression(Gzip))
		var plain bytes.Buffer
		a, err := OpenBytes(z, WithCompression(Gzip), WithFormat(a2f(name)))
		must(t, err)
		w, err := NewWriter(&plain, WithFormat(a.Format()))
		must(t, err)
		for e, err := range a.Entries() {
			must(t, err)
			must(t, w.Copy(e))
		}
		must(t, w.Close())
		got := describe(t, plain.Bytes())
		if name == "cpio" {
			// A stream gives the other names after the content, so the
			// entries between them move ahead.
			g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
			slices.Sort(g)
			slices.Sort(w)
			got, want = strings.Join(g, "\n"), strings.Join(w, "\n")
		}
		if got != want {
			t.Errorf("%s from a stream:\n got %s\nwant %s", name, got, want)
		}
	}
}

func a2f(name string) Format {
	return map[string]Format{"tar": FormatTar, "cpio": FormatCpio, "ar": FormatAr}[name]
}

func TestCopyKeepsZipBytes(t *testing.T) {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	must(t, zw.Add(&zip.Header{Name: "a", Method: zip.Deflate}, bytes.Repeat([]byte("abc"), 1000)), zw.Close())
	source := b.Bytes()
	raw := func(data []byte, name, password string) ([]byte, uint16) {
		r, err := zip.OpenBytes(data, zip.WithPassword(password))
		must(t, err)
		for e, err := range r.Entries() {
			must(t, err)
			if e.Name != name {
				continue
			}
			rc, err := e.OpenRaw()
			must(t, err)
			stored, err := io.ReadAll(rc)
			must(t, err)
			content, err := e.Append(nil)
			must(t, err)
			if len(content) != 3000 {
				t.Fatal("content", len(content))
			}
			return stored, e.Flags
		}
		t.Fatal("no entry", name)
		return nil, 0
	}
	want, _ := raw(source, "a", "")
	if got, _ := raw(copyAll(t, source, nil, WithLevel(0), WithZipMethod(zip.PPMd)), "a", ""); !bytes.Equal(got, want) {
		t.Error("not copied raw")
	}
	// A password encrypts what was not encrypted, and leaves what was.
	secret := copyAll(t, source, nil, WithPassword("one"))
	stored, flags := raw(secret, "a", "one")
	if flags&zip.FlagEncrypted == 0 {
		t.Error("copied into an encrypted archive in the clear")
	}
	if got, _ := raw(copyAll(t, secret, nil, WithPassword("two")), "a", "one"); !bytes.Equal(got, stored) {
		t.Error("encrypted entry not copied raw")
	}
	// From a stream there is nothing raw to copy.
	for _, c := range []struct {
		data []byte
		ok   bool
	}{{source, true}, {secret, false}} {
		a, err := NewStreamReader(bytes.NewReader(c.data), WithPassword("one"))
		must(t, err)
		var out bytes.Buffer
		w, err := NewWriter(&out, WithFormat(FormatZip))
		must(t, err)
		for e, err := range a.Entries() {
			must(t, err)
			if err := w.Copy(e); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrUnsupported) {
				t.Error(err)
			}
		}
		must(t, w.Close())
	}
}

func TestCopyAppliesChanges(t *testing.T) {
	for name, data := range richArchives(t) {
		a, err := OpenBytes(data)
		must(t, err)
		var out seekBuffer
		w, err := NewWriter(&out, WithFormat(a.Format()))
		must(t, err)
		later := stampB.AddDate(1, 0, 0)
		renamed := map[string]bool{}
		for e, err := range a.Entries() {
			must(t, err)
			// A file of its own, of which no other name or link depends.
			if e.Name == "d/x" || e.Name == "b" || e.Name == "big" || e.Name == "between" || e.Name == "f" || e.Name == "d/first" ||
				e.Name == "a-rather-long-member-name.o" {
				e.Name, e.Modified = "renamed", later
				renamed[name] = true
			}
			must(t, w.Copy(e))
		}
		must(t, w.Close())
		found := false
		b, err := OpenBytes(out.b)
		must(t, err)
		for e, err := range b.Entries() {
			must(t, err)
			if e.Name == "renamed" {
				// A compound file records no times of streams.
				found = e.Modified.Equal(later) || name == "cfb"
			}
		}
		if !found || !renamed[name] {
			t.Error(name, "change not applied")
		}
	}
}

func TestCopyBetweenFormats(t *testing.T) {
	for from, data := range richArchives(t) {
		for _, to := range []Format{FormatTar, FormatZip, FormatCpio, FormatISO} {
			a, err := OpenBytes(data)
			must(t, err)
			w, err := NewWriter(io.Discard, WithFormat(to))
			must(t, err)
			for e, err := range a.Entries() {
				must(t, err)
				if err := w.Copy(e); err != nil && !errors.Is(err, ErrUnsupported) && a.Format() != to {
					t.Error(from, to, e.Name, err)
				}
			}
			must(t, w.Close())
		}
	}
}

func TestCopyWithoutTheContentOfALink(t *testing.T) {
	a, err := OpenBytes(richArchives(t)["cpio"])
	must(t, err)
	w, err := NewWriter(io.Discard, WithFormat(FormatCpio))
	must(t, err)
	for e, err := range a.Entries() {
		must(t, err)
		if e.Name != "three" {
			must(t, w.Copy(e))
		}
	}
	if err := w.Close(); !errors.Is(err, ErrUnsupported) {
		t.Error("content lost in silence:", err)
	}
}

func TestCopyEncrypted7z(t *testing.T) {
	var data seekBuffer
	sw := sevenzip.NewWriter(&data, sevenzip.WithEncryption("pw"))
	must(t, sw.Add(&sevenzip.Header{Name: "f"}, []byte("secret")), sw.Close())
	a, err := OpenBytes(data.b, WithPassword("pw"))
	must(t, err)
	var plain seekBuffer
	w, err := NewWriter(&plain, WithFormat(FormatSevenZip))
	must(t, err)
	for e, err := range a.Entries() {
		must(t, err)
		if err := w.Copy(e); !errors.Is(err, ErrUnsupported) {
			t.Error("decrypted into the clear:", err)
		}
	}
	got := copyAll(t, data.b, []Option{WithPassword("pw")}, WithPassword("other"))
	if _, err := OpenBytes(got, WithPassword("pw")); err == nil {
		t.Log("header not encrypted")
	}
	if l := describe(t, got, WithPassword("other")); !strings.Contains(l, `"secret"`) {
		t.Error(l)
	}
}

func TestRefusedEntryLeavesTheWriterUsable(t *testing.T) {
	for _, f := range []Format{FormatTar, FormatZip, FormatCpio, FormatAr, FormatISO, FormatCFB, FormatSevenZip} {
		var out seekBuffer
		w, err := NewWriter(&out, WithFormat(f))
		must(t, err)
		must(t, w.Add(&Entry{Name: "a"}, []byte("1")))
		for _, bad := range []error{
			w.Add(&Entry{Name: "s", Type: EntryType(99)}, nil),
			w.Add(&Entry{}, nil),
			w.Copy(&Entry{Name: "made-by-hand"}),
		} {
			if bad == nil {
				t.Error(f, "accepted")
			}
		}
		must(t, w.Add(&Entry{Name: "b"}, []byte("2")), w.Close())
		if got := listing(t, out.b); !slices.Equal(got, []string{"a=1", "b=2"}) {
			t.Error(f, got)
		}
	}
	// A tree added in part is not a refusal.
	w, err := NewWriter(io.Discard)
	must(t, err)
	if err := w.AddPath("no such file", ""); !errors.Is(err, fs.ErrNotExist) || w.Close() != err {
		t.Error(err)
	}
	// Content that fails once some of it is written is not.
	w, err = NewWriter(io.Discard)
	must(t, err)
	err = w.AddFrom(&Entry{Name: "a", Size: 3}, iotest.ErrReader(io.ErrClosedPipe))
	if err == nil || w.Close() != err {
		t.Error("the failure must stay:", err)
	}
}

func TestOpenName(t *testing.T) {
	add := func(w *Writer) error {
		return errors.Join(w.Add(&Entry{Name: "a"}, []byte("first")), w.Add(&Entry{Name: "b/c"}, []byte("second")),
			w.Add(&Entry{Name: "a"}, []byte("again")))
	}
	read := func(rc io.ReadCloser, err error) string {
		t.Helper()
		must(t, err)
		defer rc.Close()
		b, err := io.ReadAll(rc)
		must(t, err)
		return string(b)
	}
	for _, f := range []Format{FormatTar, FormatZip, FormatCpio, FormatAr} {
		for _, c := range []Compression{NoCompression, Gzip, Zstd, BZip2, Brotli} {
			data := build(t, add, WithFormat(f), WithCompression(c))
			a, err := OpenBytes(data, WithFileName("x.br"), WithFormat(f), WithCompression(c))
			must(t, err)
			var kept []*Entry
			for e, err := range a.Entries() {
				must(t, err)
				kept = append(kept, e)
			}
			got := []string{read(a.OpenName("b/c")), read(a.OpenName("a")),
				read(kept[2].Open()), read(kept[0].Open()), read(kept[0].Open())}
			if !slices.Equal(got, []string{"second", "first", "again", "first", "first"}) {
				t.Error(f, c, got)
			}
			if _, err := a.OpenName("b"); !errors.Is(err, fs.ErrNotExist) {
				t.Error(f, c, err)
			}
			a.Close()
			if c != NoCompression {
				if _, err := kept[0].Open(); err == nil {
					t.Error(f, c, "opened after Close")
				}
			}
		}
	}
	// Opening again is under the limits the archive was opened with.
	data := build(t, add, WithCompression(Gzip))
	a, err := OpenBytes(data, WithLimits(Limits{MaxEntrySize: 5}))
	must(t, err)
	if _, err := a.OpenName("b/c"); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
}

func TestZipMethod(t *testing.T) {
	for _, m := range zipMethods {
		data := build(t, func(w *Writer) error {
			return w.Add(&Entry{Name: "a"}, bytes.Repeat([]byte("method "), 100))
		}, WithFormat(FormatZip), WithZipMethod(m))
		r, err := zip.OpenBytes(data)
		must(t, err)
		for e, err := range r.Entries() {
			must(t, err)
			got, err := e.Append(nil)
			must(t, err)
			if e.Method != m || len(got) != 700 {
				t.Error(m, e.Method, len(got))
			}
		}
	}
	if _, err := NewWriter(io.Discard, WithFormat(FormatZip), WithZipMethod(1)); !errors.Is(err, ErrUnsupported) {
		t.Error(err)
	}
}

// An image and an ar archive wait in a file, which does not stay.
func TestCreateSpools(t *testing.T) {
	for _, name := range []string{"x.iso", "x.ar", "x.ar.gz"} {
		dir := t.TempDir()
		for _, commit := range []bool{true, false} {
			w, err := Create(filepath.Join(dir, name))
			must(t, err)
			must(t, w.Add(&Entry{Name: "a"}, make([]byte, 100000)))
			list, err := os.ReadDir(dir)
			must(t, err)
			var spooled int64
			for _, d := range list {
				// Not d.Info: on Windows a listing can hold an old size for an open file.
				info, err := os.Stat(filepath.Join(dir, d.Name()))
				must(t, err)
				if strings.HasSuffix(d.Name(), ".tmp") {
					spooled = max(spooled, info.Size())
				}
			}
			if spooled < 100000 {
				t.Error(name, "content not in a file:", spooled)
			}
			if commit {
				must(t, w.Close())
			} else {
				must(t, w.Discard())
			}
			list, err = os.ReadDir(dir)
			must(t, err)
			if len(list) != 1 || list[0].Name() != name {
				t.Error(name, list)
			}
		}
	}
}

func TestExistingFileIsErrExist(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "a"), nil, 0o644))
	a, err := OpenBytes(build(t, func(w *Writer) error { return w.Add(&Entry{Name: "a"}, nil) }))
	must(t, err)
	if _, err := a.Extract(dir); !errors.Is(err, fs.ErrExist) || !errors.Is(err, ErrUnsafePath) {
		t.Error(err)
	}
}

// Whatever an archive holds, copying it ends in an archive or an error.
func FuzzCopy(f *testing.F) {
	for _, data := range richArchives(&testing.T{}) {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		a, err := OpenBytes(data, WithLimits(Limits{MaxEntries: 100, MaxTotalSize: 1 << 20}))
		if err != nil || a.Format() == FormatCab || a.Format() == FormatRar {
			return
		}
		var out seekBuffer
		w, err := NewWriter(&out, WithFormat(a.Format()), WithCompression(a.Compression()))
		if err != nil {
			return
		}
		for e, err := range a.Entries() {
			if err != nil || w.Copy(e) != nil {
				break
			}
		}
		w.Close()
	})
}
