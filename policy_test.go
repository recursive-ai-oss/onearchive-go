package onearchive

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestUnknownPolicyIsRefused(t *testing.T) {
	data := build(t, func(w *Writer) error {
		return w.Add(&Entry{Name: "out", Type: TypeSymlink, Linkname: "../outside"}, nil)
	})
	for name, o := range map[string]ExtractOption{
		"links": WithSymlinks(LinkPolicy(99)), "existing": WithExisting(ExistingPolicy(99)),
		"damaged": WithDamagedEntries(DamagedPolicy(99)),
	} {
		a, err := OpenBytes(data)
		must(t, err)
		dir := filepath.Join(t.TempDir(), "target")
		if _, err := a.Extract(dir, o); !errors.Is(err, fs.ErrInvalid) {
			t.Error(name, err)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Error(name, "something was written:", err)
		}
	}
}

// The target of a link is judged under every policy but the one that says not
// to, so a value that nothing handled cannot switch the check off.
func TestLinkTargetsAreCheckedUnlessUnsafe(t *testing.T) {
	for _, p := range []LinkPolicy{LinkSafe, 99} {
		x := &extractor{cfg: &config{symlinks: p}}
		if err := x.symlink(&Entry{Name: "out", Type: TypeSymlink, Linkname: "/outside"}, "", ""); !errors.Is(err, ErrUnsafePath) {
			t.Error(p, err)
		}
	}
}
