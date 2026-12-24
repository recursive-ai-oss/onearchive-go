package onearchive_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"recursiveai.org/go/onearchive"
)

// The directories that only paths ask for are counted against MaxEntries.
func TestExtractCountsImpliedDirectories(t *testing.T) {
	var b bytes.Buffer
	w, err := onearchive.NewWriter(&b, onearchive.WithFormat(onearchive.FormatTar))
	if err != nil {
		t.Fatal(err)
	}
	// Three implied, a directory entry of its own, then one already there and
	// two more implied.
	for _, e := range []*onearchive.Entry{{Name: "a/b/c/f"}, {Name: "d/", Type: onearchive.TypeDir}, {Name: "d/g"}, {Name: "a/x/y/f"}} {
		if err := w.Add(e, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "deep.tar")
	if err := os.WriteFile(source, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	extract := func(limit int64) (string, error) {
		dir := t.TempDir()
		_, err := onearchive.Extract(source, dir, onearchive.WithLimits(onearchive.Limits{MaxEntries: limit}))
		return dir, err
	}
	if _, err := extract(5); err != nil {
		t.Fatalf("five implied directories: %v", err)
	}
	dir, err := extract(4)
	var l *onearchive.LimitError
	if !errors.As(err, &l) || l.Limit != "MaxEntries" || l.Entry != "a/x/y/f" || l.Value != 5 {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a", "x")); err != nil {
		t.Errorf("the fourth directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a", "x", "y")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory over the limit: %v", err)
	}
}
