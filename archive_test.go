package onearchive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"recursiveai.org/go/onearchive/lz4"
	"recursiveai.org/go/onearchive/tar"
)

type member struct {
	h    tar.Header
	data string
}

func dir(name string) member        { return member{h: tar.Header{Name: name, Type: tar.TypeDir}} }
func file(name, data string) member { return member{tar.Header{Name: name}, data} }
func symlink(name, target string) member {
	return member{h: tar.Header{Name: name, Type: tar.TypeSymlink, Linkname: target}}
}
func hardlink(name, target string) member {
	return member{h: tar.Header{Name: name, Type: tar.TypeLink, Linkname: target}}
}

func makeTar(t testing.TB, members ...member) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b, tar.WithRecordSize(512))
	for _, m := range members {
		if err := w.Add(&m.h, []byte(m.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func extract(t testing.TB, data []byte, target string, opts ...ExtractOption) (ExtractResult, error) {
	t.Helper()
	a, err := OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	return a.Extract(target, opts...)
}

// sandbox returns a target inside a directory that must stay untouched but for
// it, and a check of that.
func sandbox(t testing.TB) (target string, check func()) {
	t.Helper()
	box := t.TempDir()
	target = filepath.Join(box, "a", "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, "secret"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	return target, func() {
		t.Helper()
		for dir, want := range map[string]int{box: 2, filepath.Join(box, "a"): 1} {
			if names, err := os.ReadDir(dir); err != nil || len(names) != want {
				t.Error("written outside the target:", names, err)
			}
		}
		if b, err := os.ReadFile(filepath.Join(box, "secret")); err != nil || string(b) != "secret" {
			t.Error("a file outside changed:", string(b), err)
		}
	}
}

func TestRules(t *testing.T) {
	through := []ExtractOption{WithWriteThroughSymlinks()}
	overwrite := []ExtractOption{WithExisting(ExistingOverwrite)}
	for _, c := range []struct {
		name    string
		rule    string
		opts    []ExtractOption
		members []member
		// makesLink: a symbolic link is created before the refusal.
		makesLink bool
	}{
		{"parent", RulePathTraversal, nil, []member{file("../x", "")}, false},
		{"backslash", RulePathTraversal, nil, []member{file(`a\..\..\x`, "")}, false},
		{"root", RuleAbsolutePath, nil, []member{file("/x", "")}, false},
		{"drive", RuleAbsolutePath, nil, []member{file("C:/x", "")}, false},
		{"dot file", RuleInvalidName, nil, []member{file(".", "")}, false},
		{"link up", RuleLinkEscape, nil, []member{symlink("s", "../..")}, false},
		{"link absolute", RuleLinkEscape, nil, []member{symlink("s", "/etc")}, false},
		{"link dots after name", RuleLinkEscape, nil, []member{symlink("here", "."), symlink("out", "here/..")}, true},
		{"written through", RuleLinkWriteThrough, nil, []member{dir("d"), symlink("s", "d"), file("s/f", "")}, true},
		// A link written through a link lands higher than its name says, so it
		// is judged where it lands.
		{"relocated link", RuleLinkEscape, through, []member{dir("a"), symlink("a/b", ".."), symlink("a/b/c", ".."), file("c/x", "")}, true},
		{"relocated twice", RuleLinkEscape, through, []member{dir("d/e"), symlink("d/e/up", "../.."), symlink("d/e/up/x", "../.."), file("x/x", "")}, true},
		{"loop", RuleLinkWriteThrough, through, []member{symlink("a", "b"), symlink("b", "a"), file("a/x", "")}, true},
		{"unsafe link alone", RuleLinkWriteThrough, []ExtractOption{WithSymlinks(LinkUnsafe)}, []member{symlink("s", "../.."), file("s/x", "")}, true},
		{"hard link out", RuleHardlinkTarget, nil, []member{hardlink("h", "../../secret")}, false},
		{"hard link self", RuleHardlinkTarget, nil, []member{hardlink("h", "h")}, false},
		{"hard link to link", RuleHardlinkTarget, nil, []member{file("f", ""), symlink("s", "f"), hardlink("h", "s")}, true},
		{"device", RuleSpecialFile, nil, []member{{h: tar.Header{Name: "d", Type: tar.TypeChar}}}, false},
		{"twice", RuleExistingFile, nil, []member{file("f", "1"), file("f", "2")}, false},
		{"file as parent", RuleExistingFile, overwrite, []member{file("f", "1"), file("f/g", "2")}, false},
		{"directory with content", RuleExistingFile, overwrite, []member{file("d/f", ""), symlink("d", ".")}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.makesLink {
				needSymlinks(t)
			}
			target, check := sandbox(t)
			_, err := extract(t, makeTar(t, c.members...), target, c.opts...)
			var unsafe *UnsafePathError
			if !errors.As(err, &unsafe) || unsafe.Rule != c.rule || !errors.Is(err, ErrUnsafePath) {
				t.Errorf("got %v, want rule %s", err, c.rule)
			}
			check()
		})
	}
}

func TestDiskLink(t *testing.T) {
	needSymlinks(t)
	target, check := sandbox(t)
	if err := os.Symlink(filepath.Join("..", ".."), filepath.Join(target, "out")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		m    member
		opts []ExtractOption
		rule string
	}{
		{file("out/secret", "x"), nil, RuleLinkWriteThrough},
		{file("out/secret", "x"), []ExtractOption{WithWriteThroughSymlinks(), WithExisting(ExistingOverwrite)}, RuleLinkWriteThrough},
		{symlink("s", "out/secret"), nil, RuleLinkEscape},
	} {
		_, err := extract(t, makeTar(t, c.m), target, c.opts...)
		var unsafe *UnsafePathError
		if !errors.As(err, &unsafe) || unsafe.Rule != c.rule {
			t.Error(err)
		}
	}
	// Both options together allow it.
	box := filepath.Dir(filepath.Dir(target))
	_, err := extract(t, makeTar(t, file("out/allowed", "x")), target, WithWriteThroughSymlinks(), WithSymlinks(LinkUnsafe))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(box, "allowed")); err != nil {
		t.Error(err)
	}
	check()
}

func TestHardLinkOntoItsTarget(t *testing.T) {
	target, check := sandbox(t)
	res, err := extract(t, makeTar(t, file("f", "body"), hardlink("f", "f"), hardlink("g", "f")), target, WithExisting(ExistingOverwrite))
	if err != nil || res.Extracted != 3 {
		t.Fatal(res, err)
	}
	for _, name := range []string{"f", "g"} {
		if b, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(b) != "body" {
			t.Error(name, string(b), err)
		}
	}
	check()
}

func TestSkipDirectoryOntoFile(t *testing.T) {
	target, _ := sandbox(t)
	res, err := extract(t, makeTar(t, file("f", "old"), dir("f")), target, WithExisting(ExistingSkip))
	if err != nil || res.Skipped != 1 {
		t.Error(res, err)
	}
}

// cancelAt cancels once the given offset has been read.
type cancelAt struct {
	r      io.Reader
	left   int
	cancel context.CancelFunc
}

func (c *cancelAt) Read(p []byte) (int, error) {
	n, err := c.r.Read(p[:min(len(p), 4096)])
	if c.left -= n; c.left <= 0 {
		c.cancel()
	}
	return n, err
}

func TestPartialFilesAreRemoved(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	data := makeTar(t, file("a", "1"), file("b", big))

	ctx, cancel := context.WithCancel(context.Background())
	a, err := NewStreamReader(&cancelAt{bytes.NewReader(data), 1 << 19, cancel})
	if err != nil {
		t.Fatal(err)
	}
	target, _ := sandbox(t)
	res, err := a.ExtractContext(ctx, target)
	if err != context.Canceled || res.Extracted != 1 {
		t.Error(res, err)
	}
	if _, err := os.Stat(filepath.Join(target, "b")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the partial file stayed", err)
	}

	a, err = NewStreamReader(bytes.NewReader(data[:1<<19]))
	if err != nil {
		t.Fatal(err)
	}
	target, _ = sandbox(t)
	if _, err := a.Extract(target); !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(target, "b")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the truncated file stayed", err)
	}
	if _, err := a.Extract(target); !errors.Is(err, ErrUnsupported) {
		t.Error("a stream was read twice:", err)
	}
}

func packLZ4(t testing.TB, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := lz4.NewWriter(&b, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Write(data)
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDetection(t *testing.T) {
	tarball := makeTar(t, file("f", "body"))
	for _, c := range []struct {
		name   string
		data   []byte
		format Format
		comp   Compression
		entry  string
	}{
		{"x.bin", tarball, FormatTar, NoCompression, "f"},
		{"x.bin", packLZ4(t, tarball), FormatTar, LZ4, "f"},
		{"a.txt.lz4", packLZ4(t, []byte("text")), FormatSingle, LZ4, "a.txt"},
		{"", packLZ4(t, []byte("text")), FormatSingle, LZ4, "data"},
		{"disk.img.lz4", packLZ4(t, make([]byte, 2048)), FormatSingle, LZ4, "disk.img"},
		{"a.tlz4", packLZ4(t, make([]byte, 1024)), FormatTar, LZ4, ""},
		{"empty.tar", make([]byte, 1024), FormatTar, NoCompression, ""},
		// A first name that looks like another format's magic.
		{"x", makeTar(t, file("070707", "")), FormatTar, NoCompression, "070707"},
		{"x", makeTar(t, file("LZIP", "")), FormatTar, NoCompression, "LZIP"},
		{"x", makeTar(t, file("MSCF", "")), FormatTar, NoCompression, "MSCF"},
	} {
		a, err := OpenBytes(c.data, WithFileName(c.name))
		if err != nil {
			t.Error(c.name, err)
			continue
		}
		var first string
		for range 2 { // the second pass starts over
			first = ""
			for e, err := range a.Entries() {
				if err != nil {
					t.Fatal(c.name, err)
				}
				rc, err := e.Open()
				if err != nil {
					t.Fatal(c.name, err)
				}
				if _, err := io.ReadAll(rc); err != nil {
					t.Fatal(c.name, err)
				}
				if first == "" {
					first = e.Name
				}
			}
		}
		if a.Format() != c.format || a.Compression() != c.comp || first != c.entry {
			t.Error(c.name, a.Format(), a.Compression(), first)
		}
	}
	for data, want := range map[string]error{
		"": ErrFormat, "plain text": ErrFormat, "7z\xbc\xaf\x27\x1c": ErrUnsupported, "BZh9": ErrFormat,
		string(packLZ4(t, []byte("7z\xbc\xaf\x27\x1c"))): ErrUnsupported,
	} {
		if _, err := OpenBytes([]byte(data)); !errors.Is(err, want) {
			t.Errorf("%q: %v", data, err)
		}
	}
}

func TestLimits(t *testing.T) {
	zeros := packLZ4(t, make([]byte, 1<<20))
	tarball := makeTar(t, file("a", "12345"), file("b", "67890"))
	for _, c := range []struct {
		data  []byte
		limit Limits
		want  string
	}{
		{tarball, Limits{MaxEntries: 1}, "MaxEntries"},
		{tarball, Limits{MaxTotalSize: 9}, "MaxTotalSize"},
		{zeros, Limits{MaxTotalSize: 1000}, "MaxTotalSize"},
		{zeros, Limits{MaxEntrySize: 1000}, "MaxEntrySize"},
	} {
		target, _ := sandbox(t)
		a, err := OpenBytes(c.data, WithFileName("data.lz4")) // else zeros are an empty tar
		if err != nil {
			t.Fatal(err)
		}
		// Limits given at extraction replace those of the opening.
		_, err = a.Extract(target, WithLimits(c.limit))
		var le *LimitError
		if !errors.As(err, &le) || le.Limit != c.want {
			t.Error(c.want, err)
		}
		if _, err := os.Stat(filepath.Join(target, "data")); !errors.Is(err, fs.ErrNotExist) {
			t.Error("the partial file stayed", err)
		}
	}
}

type closable struct {
	*bytes.Reader
	closed bool
}

func (c *closable) Close() error { c.closed = true; return nil }

// Damaged files, as recovery reports them, are counted and handled by policy.
func TestDamagedEntries(t *testing.T) {
	for _, c := range []struct {
		policy             DamagedPolicy
		extracted, skipped int
		fails              bool
	}{{DamagedKeep, 1, 0, false}, {DamagedSkip, 0, 1, false}, {DamagedFail, 0, 0, true}} {
		a, err := OpenBytes(makeTar(t), WithFileName("x.tar"))
		if err != nil {
			t.Fatal(err)
		}
		e := &Entry{Name: "f", Size: 1, Damaged: true}
		e.open = func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("x")), nil }
		a.next = &oneEntry{e}
		target, _ := sandbox(t)
		res, err := a.Extract(target, WithDamagedEntries(c.policy))
		if errors.Is(err, ErrFormat) != c.fails || res.Extracted != c.extracted || res.Skipped != c.skipped ||
			res.Damaged != 1 || !slices.Equal(res.DamagedNames, []string{"f"}) {
			t.Error(c.policy, res, err)
		}
	}
}

func TestCloseLeavesCallersReaderOpen(t *testing.T) {
	r := &closable{Reader: bytes.NewReader(makeTar(t, file("f", "")))}
	a, err := NewReader(r, r.Size())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil || r.closed {
		t.Error(err, r.closed)
	}
}

// Whatever the archive holds, nothing outside the target changes.
func FuzzExtract(f *testing.F) {
	for _, data := range [][]byte{smallISO(f), []byte("MSCF\x00\x00\x00\x00"), []byte("Rar!\x1a\x07\x01\x00"), linked(f), packBzip2(f, linked(f)), []byte("!<arch>\nf/              0           0     0     644     4         `\nbody")} {
		f.Add(data, uint8(0))
	}
	f.Add(makeTar(f, dir("a"), symlink("a/b", ".."), symlink("a/b/c", ".."), file("c/x", "x")), uint8(1))
	f.Add(makeTar(f, symlink("s", "."), file("s/../x", "x"), hardlink("h", "x")), uint8(3))
	f.Add(makeTar(f, file("d/f", "x"), hardlink("h", "d/f"), dir("d"), symlink("d/f", "../h")), uint8(2))
	f.Add(packLZ4(f, makeTar(f, file("f", "x"))), uint8(0))
	f.Add([]byte("PK\x05\x06"+strings.Repeat("\x00", 18)), uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, flags uint8) {
		a, err := OpenBytes(data, WithLimits(Limits{MaxEntries: 64, MaxTotalSize: 1 << 20}))
		if err != nil {
			return
		}
		var opts []ExtractOption
		if flags&1 != 0 {
			opts = append(opts, WithWriteThroughSymlinks())
		}
		if flags&2 != 0 {
			opts = append(opts, WithExisting(ExistingOverwrite))
		}
		if flags&4 != 0 {
			opts = append(opts, WithSanitizedPaths())
		}
		opts = append(opts, WithoutPermissions())
		target, check := sandbox(t)
		a.Extract(target, opts...)
		check()
	})
}
