package tar

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"
)

type file struct {
	h    Header
	data []byte
}

func sample() []file {
	long := strings.Repeat("d/", 55) + "café"
	return []file{
		{Header{Name: "dir/", Type: TypeDir, UnixMode: 0o755, Modified: time.Unix(1700000000, 0).UTC()}, nil},
		{Header{Name: "dir/a", UnixMode: 0o4640, UID: 1 << 30, GID: 7, Uname: "é", Gname: strings.Repeat("g", 40),
			Modified: time.Unix(-2, 5e8).UTC(), Accessed: time.Unix(10, 1).UTC(), Changed: time.Unix(11, 0).UTC(),
			PaxRecords: map[string]string{"comment": "a=b\nc"}}, bytes.Repeat([]byte("x"), 1300)},
		{Header{Name: long, Type: TypeSymlink, Linkname: long + "/target"}, nil},
		{Header{Name: "hard", Type: TypeLink, Linkname: "dir/a"}, nil},
		{Header{Name: "null", Type: TypeChar, DevMajor: 1, DevMinor: 3}, nil},
		{Header{Name: "empty"}, nil},
	}
}

func write(t testing.TB, files []file, opts ...WriterOption) []byte {
	t.Helper()
	var b bytes.Buffer
	w := NewWriter(&b, opts...)
	for _, f := range files {
		if err := w.Add(&f.h, f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// onlyReader hides every method but Read.
type onlyReader struct{ r io.Reader }

func (o onlyReader) Read(p []byte) (int, error) { return o.r.Read(p) }

// readAll reads every entry and its content.
func readAll(r *Reader) ([]*Entry, [][]byte, error) {
	var entries []*Entry
	var data [][]byte
	for e, err := range r.Entries() {
		if err != nil {
			return entries, data, err
		}
		b, err := e.Append(nil)
		if err != nil {
			return entries, data, err
		}
		entries, data = append(entries, e), append(data, b)
	}
	return entries, data, nil
}

func TestRoundTrip(t *testing.T) {
	files := sample()
	archive := write(t, files)
	if len(archive)%DefaultRecordSize != 0 || !bytes.Equal(archive, write(t, files)) {
		t.Fatal("not padded or not repeatable")
	}
	for name, src := range map[string]io.Reader{
		"seekable": bytes.NewReader(archive),
		"stream":   iotest.OneByteReader(bytes.NewReader(archive)),
	} {
		entries, data, err := readAll(NewReader(src))
		if err != nil || len(entries) != len(files) {
			t.Fatal(name, len(entries), err)
		}
		for i, e := range entries {
			w := files[i].h
			if e.Name != w.Name || e.Linkname != w.Linkname || !bytes.Equal(data[i], files[i].data) ||
				e.UID != w.UID || e.GID != w.GID || e.Uname != w.Uname || e.Gname != w.Gname ||
				e.DevMajor != w.DevMajor || e.DevMinor != w.DevMinor || e.IsDir() != (w.Type == TypeDir) ||
				!e.Accessed.Equal(w.Accessed) || !e.Changed.Equal(w.Changed) ||
				!w.Modified.IsZero() && !e.Modified.Equal(w.Modified) {
				t.Errorf("%s: entry %d: got %+v", name, i, e.Header)
			}
		}
		if r := entries[1].Records(); r["comment"] != "a=b\nc" {
			t.Error(name, r)
		}
	}

	// Writing the headers that were read gives the same bytes.
	entries, data, err := readAll(OpenBytes(archive))
	if err != nil {
		t.Fatal(err)
	}
	var again []file
	for i, e := range entries {
		again = append(again, file{e.Header, data[i]})
	}
	if !bytes.Equal(write(t, again), archive) {
		t.Error("rewriting what was read changes the archive")
	}
}

func TestModeZero(t *testing.T) {
	var h Header
	h.SetMode(0)
	h.Name = "f"
	first := write(t, []file{{h, nil}})
	e, err := OpenBytes(first).Next()
	if err != nil || e.UnixMode != NoPermissions || e.Mode() != 0 || string(first[100:108]) != "0000000\x00" {
		t.Fatal(err, e.UnixMode, e.Mode())
	}
	if !bytes.Equal(write(t, []file{{e.Header, nil}}), first) {
		t.Error("a mode of zero is not written back")
	}
}

// A directory has no content whatever its size field says.
func TestDirectorySizeIgnored(t *testing.T) {
	archive := slices.Concat(block("d", '5', 512, nil), member('0', "x"), make([]byte, 512))
	if entries, _, err := readAll(OpenBytes(archive)); err != nil || len(entries) != 2 {
		t.Error(len(entries), err)
	}
}

func TestCreateMatchesAdd(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 1000)
	h := Header{Name: "f", Size: int64(len(data))}
	var b bytes.Buffer
	w := NewWriter(&b)
	e, err := w.Create(&h)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range slices.Chunk(data, 7) {
		if _, err := e.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := e.Write([]byte("more")); n != 0 || !errors.Is(err, ErrWriteTooLong) {
		t.Error(n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.Bytes(), write(t, []file{{h, data}})) {
		t.Error("Create and Add differ")
	}
}

func TestWriterErrors(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b, WithFormat(FormatUSTAR))
	for _, h := range []Header{
		{},
		{Name: "f", UID: 1 << 21},
		{Name: "f", Modified: time.Unix(-1, 0)},
		{Name: "f", PaxRecords: map[string]string{"comment": "x"}},
		{Name: strings.Repeat("n", 101)},
		{Name: "f\x00"},
		{Name: "f", Type: 'Z'},
	} {
		if err := w.Add(&h, nil); !errors.Is(err, ErrHeader) {
			t.Errorf("%+v: %v", h, err)
		}
	}
	if b.Len() != 0 {
		t.Error("a refused header was written")
	}
	for _, o := range []WriterOption{WithRecordSize(0), WithRecordSize(1000), WithFormat(FormatGNU)} {
		if NewWriter(io.Discard, o).Close() == nil {
			t.Error("bad option accepted")
		}
	}

	w = NewWriter(io.Discard)
	if _, err := w.Create(&Header{Name: "f", Size: 3}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("short entry:", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewWriter(io.Discard).AddContext(ctx, &Header{Name: "f"}, nil); err != context.Canceled {
		t.Error(err)
	}
}

type closeCounter struct {
	bytes.Buffer
	closes int
}

func (c *closeCounter) Close() error { c.closes++; return nil }

func TestCloseLeavesCallersStreamsOpen(t *testing.T) {
	var c closeCounter
	w := NewWriter(&c)
	if err := errors.Join(w.Add(&Header{Name: "f"}, []byte("x")), w.Close(), w.Close()); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&c)
	if _, _, err := readAll(r); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || c.closes != 0 {
		t.Error(c.closes, err)
	}
}

func TestOpenRules(t *testing.T) {
	archive := write(t, []file{{Header{Name: "a"}, []byte("first")}, {Header{Name: "b"}, []byte("second")}})

	r := OpenBytes(archive)
	a, _ := r.Next()
	b, _ := r.Next()
	for _, e := range []*Entry{b, a, a} {
		if got, err := e.Append(nil); err != nil || len(got) < 5 {
			t.Error(got, err)
		}
	}

	r = NewReader(onlyReader{bytes.NewReader(archive)})
	a, _ = r.Next()
	one, _ := a.Open()
	two, _ := a.Open()
	if got, err := io.ReadAll(one); err != nil || string(got) != "first" {
		t.Error(got, err)
	}
	if _, err := io.ReadAll(two); err == nil {
		t.Error("a second reader of a stream read something")
	}
	if _, err := a.Open(); !errors.Is(err, ErrUnsupported) {
		t.Error(err)
	}
	b, _ = r.Next()
	rc, _ := b.Open()
	if _, err := r.Next(); err != io.EOF {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 1)); err == nil {
		t.Error("read after Next")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenBytes(archive).NextContext(ctx); err != context.Canceled {
		t.Error(err)
	}
}

func TestTruncation(t *testing.T) {
	archive := write(t, sample(), WithRecordSize(512))
	end := len(archive) - 1024 // where the two zero blocks start
	for n := 0; n < end+512; n += 61 {
		for _, src := range []io.Reader{bytes.NewReader(archive[:n]), onlyReader{bytes.NewReader(archive[:n])}} {
			_, _, err := readAll(NewReader(src))
			if !errors.Is(err, ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("cut at %d: %v", n, err)
			}
		}
	}
	if entries, _, err := readAll(OpenBytes(archive[:end], WithOptionalEnd())); err != nil || len(entries) != 6 {
		t.Error(len(entries), err)
	}
	twice := slices.Concat(archive, archive)
	if entries, _, err := readAll(OpenBytes(twice, WithIgnoreZeros())); err != nil || len(entries) != 12 {
		t.Error(len(entries), err)
	}
}

// block builds a header block for crafted input.
func block(name string, typ byte, size int64, patches map[int]string) []byte {
	var b [blockSize]byte
	copy(b[:100], name)
	putOctal(b[100:108], 0o644)
	putOctal(b[124:136], size)
	b[156] = typ
	copy(b[257:], "ustar\x0000")
	for off, s := range patches {
		copy(b[off:], s)
	}
	seal(&b)
	return b[:]
}

func member(typ byte, data string) []byte {
	return append(block("m", typ, int64(len(data)), nil), append([]byte(data), make([]byte, padding(int64(len(data))))...)...)
}

func pax(typ byte, kv ...string) []byte {
	var data []byte
	for i := 0; i < len(kv); i += 2 {
		data = appendRecord(data, kv[i], kv[i+1])
	}
	return member(typ, string(data))
}

func TestLimits(t *testing.T) {
	end := make([]byte, 1024)
	cat := func(parts ...[]byte) []byte { return append(slices.Concat(parts...), end...) }
	huge := block("huge", '0', maxOctal11, nil)
	for _, c := range []struct {
		limit   string
		archive []byte
		opt     ReaderOption
	}{
		{"MaxEntries", cat(member('0', ""), member('0', "")), WithLimits(Limits{MaxEntries: 1})},
		{"MaxEntrySize", cat(member('0', "12")), WithLimits(Limits{MaxEntrySize: 1})},
		{"MaxTotalSize", cat(huge), nil},
		{"MaxTotalSize", cat(member('0', "12"), member('0', "34")), WithLimits(Limits{MaxTotalSize: 3})},
		{"MaxTotalSize", cat(pax('x', "GNU.sparse.size", "9999999999", "GNU.sparse.map", "0,0"), member('0', "")), nil},
		{"MaxNameLength", cat(pax('x', "path", "abcd"), member('0', "")), WithLimits(Limits{MaxNameLength: 3})},
		{"MaxNameLength", cat(block("l", '2', 0, map[int]string{157: "abcd"})), WithLimits(Limits{MaxNameLength: 3})},
		{"MaxNameDepth", cat(block("a/b/c", '0', 0, nil)), WithLimits(Limits{MaxNameDepth: 2})},
		{"MaxExtendedHeaderSize", cat(block("x", 'x', maxOctal11, nil)), nil},
		{"MaxExtendedHeaderSize", cat(block("L", 'L', 1<<21, nil)), nil},
		{"MaxExtendedHeaderSize", cat(pax('x', "a", "b"), pax('x', "a", "b"), member('0', "")), WithMaxExtendedHeaderSize(10)},
		{"MaxGlobalHeaderSize", cat(block("g", 'g', 1<<20, nil)), nil},
		{"MaxGlobalHeaderSize", cat(pax('g', "a", "1234"), pax('g', "b", "1234")), WithMaxGlobalHeaderSize(9)},
		{"MaxSparseRegions", cat(pax('x', "GNU.sparse.size", "9", "GNU.sparse.map", "0,0,1,0"), member('0', "")), WithMaxSparseRegions(1)},
		{"MaxSparseRegions", cat(pax('x', "GNU.sparse.major", "1", "GNU.sparse.minor", "0", "GNU.sparse.realsize", "9"),
			member('0', "999999999999\n"+strings.Repeat("\x00", 499))), nil},
		{"MaxSparseRegions", cat(pax('x', "GNU.sparse.size", "9", "GNU.sparse.offset", "0", "GNU.sparse.numbytes", "0",
			"GNU.sparse.offset", "1", "GNU.sparse.numbytes", "0"), member('0', "")), WithMaxSparseRegions(1)},
		{"MaxSparseRegions", cat(block("s", 'S', 0, map[int]string{257: "ustar  \x00",
			386: "00000000000\x0000000000000\x0000000000001\x0000000000000\x00", 483: "00000000011\x00"})), WithMaxSparseRegions(1)},
	} {
		var opts []ReaderOption
		if c.opt != nil {
			opts = append(opts, c.opt)
		}
		for _, src := range []io.Reader{bytes.NewReader(c.archive), onlyReader{bytes.NewReader(c.archive)}} {
			_, _, err := readAll(NewReader(src, opts...))
			var le *LimitError
			if !errors.As(err, &le) || le.Limit != c.limit || !errors.Is(err, ErrLimit) {
				t.Errorf("%s: got %v", c.limit, err)
			}
		}
	}
}

func TestGlobalRecords(t *testing.T) {
	archive := slices.Concat(pax('g', "uname", "g", "k", "1"), member('0', ""),
		pax('g', "k", "2"), pax('x', "uname", ""), member('0', ""), pax('g', "uname", ""), make([]byte, 512))
	r := OpenBytes(archive)
	entries, _, err := readAll(r)
	if err != nil || len(entries) != 2 {
		t.Fatal(err)
	}
	if a, b := entries[0], entries[1]; a.Uname != "g" || a.Records()["k"] != "1" || b.Uname != "" ||
		!maps.Equal(b.Records(), map[string]string{"k": "2"}) {
		t.Error(a.Records(), b.Records())
	}
	if g := r.GlobalRecords(); !maps.Equal(g, map[string]string{"k": "2"}) {
		t.Error(g)
	}
}

func TestGlobalCopiesBounded(t *testing.T) {
	parts := pax('g', "k", strings.Repeat("v", 60000))
	for i := range 200 {
		parts = append(parts, member('0', "")...)
		parts = append(parts, pax('g', "n", strconv.Itoa(i))...)
	}
	_, _, err := readAll(OpenBytes(append(parts, make([]byte, 512)...)))
	var le *LimitError
	if !errors.As(err, &le) || le.Limit != "MaxGlobalHeaderSize" {
		t.Error(err)
	}
	// The same record again copies nothing.
	parts = nil
	for range 200 {
		parts = append(parts, pax('g', "k", strings.Repeat("v", 60000))...)
		parts = append(parts, member('0', "")...)
	}
	if _, _, err := readAll(OpenBytes(append(parts, make([]byte, 512)...))); err != nil {
		t.Error(err)
	}
}

// Entries of a source that can seek are read while the Reader goes on.
func TestConcurrentOpen(t *testing.T) {
	var files []file
	for i := range 50 {
		files = append(files, file{Header{Name: strconv.Itoa(i)}, bytes.Repeat([]byte{byte(i)}, 700)})
	}
	var wg sync.WaitGroup
	i := 0
	for e, err := range OpenBytes(write(t, files)).Entries() {
		if err != nil {
			t.Fatal(err)
		}
		want := files[i].data
		i++
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := e.Append(nil); err != nil || !bytes.Equal(got, want) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

// gnuTar runs GNU tar, or skips the test where there is none.
func gnuTar(t *testing.T, args ...string) []byte {
	t.Helper()
	if v, err := exec.Command("tar", "--version").Output(); err != nil || !bytes.Contains(v, []byte("GNU tar")) {
		t.Skip("GNU tar is not available")
	}
	// Without --force-local, the colon in a Windows path makes it a remote host's.
	out, err := exec.Command("tar", append([]string{"--force-local"}, args...)...).Output()
	if ee, ok := err.(*exec.ExitError); ok {
		t.Log(string(ee.Stderr))
	}
	if err != nil {
		t.Fatal(args, err)
	}
	return out
}

func TestGNUTarReadsOurs(t *testing.T) {
	for _, format := range []Format{FormatPAX, FormatUSTAR} {
		data := bytes.Repeat([]byte("data"), 3000)
		files := []file{{Header{Name: "d/", Type: TypeDir}, nil}, {Header{Name: "d/" + strings.Repeat("n", 90), Modified: time.Unix(5, 0)}, data}}
		if format == FormatPAX {
			files = append(files, file{Header{Name: strings.Repeat("long/", 40) + "é", UID: 3_000_000_000}, data[:5]})
		}
		path := filepath.Join(t.TempDir(), "a.tar")
		if err := os.WriteFile(path, write(t, files, WithFormat(format)), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		gnuTar(t, "-xf", path, "-C", dir)
		for _, f := range files[1:] {
			if got, err := os.ReadFile(filepath.Join(dir, f.h.Name)); err != nil || !bytes.Equal(got, f.data) {
				t.Error(format, f.h.Name, err)
			}
		}
	}
}

func TestReadsGNUTar(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("long-name-", 15)
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	// Data between holes, enough regions for old GNU extension blocks.
	want := make([]byte, 40<<16+100)
	for i := range 40 {
		copy(want[i<<16:], "region")
		if _, err := f.WriteAt([]byte("region"), int64(i<<16)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(f.Truncate(int64(len(want))), f.Close()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args   []string
		sparse SparseFormat
	}{
		{[]string{"--format=gnu"}, NotSparse},
		{[]string{"--format=posix"}, NotSparse},
		{[]string{"--format=gnu", "-S"}, SparseOldGNU},
		{[]string{"--format=posix", "-S", "--sparse-version=0.0"}, SparsePAX00},
		{[]string{"--format=posix", "-S", "--sparse-version=0.1"}, SparsePAX01},
		{[]string{"--format=posix", "-S", "--sparse-version=1.0"}, SparsePAX10},
	} {
		archive := gnuTar(t, append(c.args, "-C", dir, "-cf", "-", name)...)
		for _, src := range []io.Reader{bytes.NewReader(archive), onlyReader{bytes.NewReader(archive)}} {
			entries, data, err := readAll(NewReader(src))
			if err != nil || len(entries) != 1 {
				t.Fatal(c.args, err)
			}
			if e := entries[0]; e.Name != name || e.Sparse != c.sparse || !bytes.Equal(data[0], want) {
				t.Error(c.args, e.Name, e.Sparse, len(data[0]))
			}
		}
	}
}

func FuzzReader(f *testing.F) {
	end := make([]byte, 1024)
	f.Add(write(f, sample(), WithRecordSize(512)))
	f.Add(write(f, sample()[:2], WithRecordSize(512)))
	f.Add(slices.Concat(pax('g', "uname", "u"), pax('x', "GNU.sparse.size", "20", "GNU.sparse.map", "0,2,10,1"), member('0', "abc"), end))
	f.Add(slices.Concat(pax('x', "GNU.sparse.major", "1", "GNU.sparse.minor", "0", "GNU.sparse.realsize", "9"),
		member('0', "1\n3\n2\n"+strings.Repeat("\x00", 506)+"ab"), end))
	f.Add(slices.Concat(pax('x', "GNU.sparse.size", "9", "GNU.sparse.offset", "3", "GNU.sparse.numbytes", "1"), member('0', "a"), end))
	f.Add(slices.Concat(block("s", 'S', 3, map[int]string{257: "ustar  \x00", 386: "00000000002\x0000000000003\x00", 482: "\x01", 483: "00000000011\x00"}),
		make([]byte, 512), []byte("abc"), make([]byte, 509), end))
	f.Add(slices.Concat(member('L', "long\x00"), member('K', "link\x00"), block("s", '2', 0, nil), member('V', "v"), member('D', "Yf\x00"), end))
	f.Fuzz(func(t *testing.T, data []byte) {
		limits := WithLimits(Limits{MaxTotalSize: 1 << 20, MaxEntries: 100})
		a, ad, aerr := readAll(NewReader(bytes.NewReader(data), limits))
		b, bd, berr := readAll(NewReader(onlyReader{bytes.NewReader(data)}, limits))
		// A source that can seek may find a truncation before an entry is
		// returned; what both return must agree.
		if (aerr == nil) != (berr == nil) || len(a) > len(b) {
			t.Fatal(len(a), len(b), aerr, berr)
		}
		for i := range a {
			if a[i].Name != b[i].Name || !bytes.Equal(ad[i], bd[i]) {
				t.Fatal("entry", i, "differs")
			}
		}
		// What was read can be written again, or is refused as a header.
		w := NewWriter(io.Discard)
		for i, e := range a {
			if !isFile(&e.Header) {
				ad[i] = nil
			}
			if err := w.Add(&e.Header, ad[i]); err != nil && !errors.Is(err, ErrHeader) {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// A name read from an archive is written back byte for byte, UTF-8 or not.
func TestRewriteKeepsStoredNames(t *testing.T) {
	names := []string{"caf\xe9", "n\xfe\xff", strings.Repeat("\xe9", 150), strings.Repeat("\x80", 101), "ü/é"}
	for _, format := range []Format{FormatPAX, FormatUSTAR} {
		for _, name := range names {
			// ustar holds neither long names nor link targets beyond ASCII
			// text, unless the bytes are the ones it was read from.
			if format == FormatUSTAR && (len(name) > 100 || name == "ü/é") {
				continue
			}
			latin := []rune{}
			for _, c := range []byte(name) {
				latin = append(latin, rune(c))
			}
			decoded := string(latin)
			if utf8.ValidString(name) {
				decoded = name
			}
			var out bytes.Buffer
			w := NewWriter(&out, WithFormat(format))
			h := &Header{Name: decoded, RawName: []byte(name), Type: TypeSymlink,
				Linkname: decoded, RawLinkname: []byte(name)}
			if err := errors.Join(w.Add(h, nil), w.Close()); err != nil {
				t.Fatalf("%v %q: %v", format, name, err)
			}
			e, err := OpenBytes(out.Bytes()).Next()
			if err != nil {
				t.Fatalf("%v %q: %v", format, name, err)
			}
			if string(e.RawName) != name || string(e.RawLinkname) != name || e.Name != decoded {
				t.Errorf("%v %q: read %q -> %q", format, name, e.RawName, e.RawLinkname)
			}

			// A new name takes the place of the stored bytes.
			e.Name, out = "other", bytes.Buffer{}
			w = NewWriter(&out, WithFormat(format))
			if err := errors.Join(w.Add(&e.Header, nil), w.Close()); err != nil {
				t.Fatalf("%v %q: %v", format, name, err)
			}
			if e, err = OpenBytes(out.Bytes()).Next(); err != nil || e.Name != "other" {
				t.Errorf("%v %q: renamed, %v, %v", format, name, e, err)
			}
		}
	}
}
