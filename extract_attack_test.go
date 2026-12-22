package onearchive

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// A directory that was there before is not the archive's to change.
func TestExistingDirectoryKeepsItsMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are not applied on Windows")
	}
	entry := dir("kept")
	entry.h.UnixMode = 0o777
	made := dir("made/sub")
	made.h.UnixMode = 0o710
	for _, c := range []struct {
		policy ExistingPolicy
		want   os.FileMode
	}{{ExistingRefuse, 0o700}, {ExistingSkip, 0o700}, {ExistingOverwrite, 0o777}} {
		target, check := sandbox(t)
		if err := os.Mkdir(filepath.Join(target, "kept"), 0o700); err != nil {
			t.Fatal(err)
		}
		// The second entry gives its mode to a directory made for the first.
		parent := dir("made")
		parent.h.UnixMode = 0o750
		if _, err := extract(t, makeTar(t, entry, made, parent), target, WithExisting(c.policy)); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]os.FileMode{"kept": c.want, "made": 0o750, "made/sub": 0o710} {
			if info, err := os.Stat(filepath.Join(target, name)); err != nil || info.Mode().Perm() != want {
				t.Error(c.policy, name, info.Mode(), err)
			}
		}
		check()
	}
}

// Directories get their modes even when a later entry is refused.
func TestModesAfterAFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are not applied on Windows")
	}
	private := dir("private")
	private.h.UnixMode = 0o700
	target, _ := sandbox(t)
	_, err := extract(t, makeTar(t, private, file("../x", "")), target)
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(target, "private")); err != nil || info.Mode().Perm() != 0o700 {
		t.Error(info.Mode(), err)
	}
}

// A junction needs no special right, and leads out of the target like a link.
func TestJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are a Windows feature")
	}
	target, check := sandbox(t)
	box := filepath.Dir(filepath.Dir(target))
	out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(target, "j"), box).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	for _, c := range []struct {
		m    member
		opts []ExtractOption
	}{
		{file("j/secret", "x"), nil},
		{file("j/new", "x"), []ExtractOption{WithExisting(ExistingOverwrite)}},
		{file("j/new", "x"), []ExtractOption{WithWriteThroughSymlinks()}},
		{dir("j/sub"), []ExtractOption{WithWriteThroughSymlinks()}},
		{symlink("s", "j/secret"), nil},
	} {
		if _, err := extract(t, makeTar(t, c.m), target, c.opts...); !errors.Is(err, ErrUnsafePath) {
			t.Error(c.m.h.Name, err)
		}
	}
	// Replacing the junction removes it, not what it leads to.
	if _, err := extract(t, makeTar(t, file("j", "x")), target, WithExisting(ExistingOverwrite)); err != nil {
		t.Error(err)
	}
	check()
}

// Names that Windows would read as another name, or as a device.
func TestWindowsNames(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the names are ordinary elsewhere")
	}
	for _, m := range []member{
		file("a.", ""), file("a ", ""), file("nul", ""), file("d/COM1.txt", ""), file("f:stream", ""),
		symlink("s", "nul"), symlink("s", "a/..."), symlink("s", "a/.. "), symlink("s", "f:stream"),
	} {
		target, check := sandbox(t)
		if _, err := extract(t, makeTar(t, m), target); !errors.Is(err, ErrUnsafePath) {
			t.Error(m.h.Name, m.h.Linkname, err)
		}
		check()
	}
}

// Two names that a file system takes for one, through case or Unicode
// normalisation, are the same file there: the second is refused, not written
// over the first. Elsewhere both are written.
func TestNamesThatCollide(t *testing.T) {
	for _, pair := range [][2]string{{"file", "FILE"}, {"caf\u00e9", "cafe\u0301"}} {
		target, check := sandbox(t)
		_, err := extract(t, makeTar(t, file(pair[0], "first"), file(pair[1], "second")), target)
		var unsafe *UnsafePathError
		if err != nil && (!errors.As(err, &unsafe) || unsafe.Rule != RuleExistingFile) {
			t.Error(err)
		}
		if b, readErr := os.ReadFile(filepath.Join(target, pair[0])); readErr != nil || string(b) != "first" {
			t.Error(pair, string(b), readErr, err)
		}
		check()
	}
}

// Nothing is written through a link by another spelling of its name.
func TestLinkByAnotherCase(t *testing.T) {
	needSymlinks(t)
	target, check := sandbox(t)
	_, err := extract(t, makeTar(t, dir("d"), symlink("link", "d"), file("LINK/x", "")), target)
	var unsafe *UnsafePathError
	if err != nil && (!errors.As(err, &unsafe) || unsafe.Rule != RuleLinkWriteThrough) {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(target, "d", "x")); err == nil {
		t.Error("written through the link")
	}
	check()
}

// The rules do not depend on the format an entry came from.
func TestRulesInEveryFormat(t *testing.T) {
	for _, name := range []string{"x.zip", "x.tar", "x.cpio", "x.ar", "x.7z", "x.iso", "x.cfb"} {
		for _, bad := range []*Entry{
			{Name: "../x"}, {Name: "/x"}, {Name: `..\x`},
			{Name: "l", Type: TypeSymlink, Linkname: "../.."},
		} {
			var b bytes.Buffer
			format, _ := DetectName(name)
			w, err := NewWriter(&b, WithFormat(format))
			if err != nil {
				t.Fatal(name, err)
			}
			var data []byte
			if bad.Type == TypeFile {
				data = []byte("x")
			}
			// A format that cannot hold the entry has nothing to refuse.
			if errors.Join(w.Add(bad, data), w.Close()) != nil {
				continue
			}
			a, err := OpenBytes(b.Bytes(), WithFileName(name))
			if err != nil {
				continue
			}
			var stored *Entry
			for e, err := range a.Entries() {
				if err == nil {
					stored = e
				}
			}
			target, check := sandbox(t)
			_, err = a.Extract(target)
			// What a writer or format rewrote into a harmless name is not at issue.
			if stored != nil && stored.Name == bad.Name && stored.Type == bad.Type && !errors.Is(err, ErrUnsafePath) {
				t.Error(name, bad.Name, bad.Linkname, err)
			}
			check()
		}
	}
}
