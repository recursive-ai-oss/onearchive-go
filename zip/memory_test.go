package zip_test

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/zip"
)

// Each entry claims its own PPMd model. Reading many small ones must not
// allocate a model for each.
func TestManyPPMdEntries(t *testing.T) {
	const memory, entries = 64 << 20, 40
	content := []byte("hello, hello, hello")
	var out bytes.Buffer
	w := zip.NewWriter(&out, zip.WithPPMd(ppmd.Params{Order: 16, Memory: memory}))
	for i := range entries {
		// Create, not Add, which would shrink the model to the content.
		e, err := w.Create(&zip.Header{Name: fmt.Sprint(i), Method: zip.PPMd})
		if err == nil {
			_, err = e.Write(content)
		}
		if err == nil {
			err = e.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, err := zip.OpenBytes(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, content) {
			t.Fatalf("%s: read %q, %v", e.Name, got, err)
		}
		if err := rc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 3*memory {
		t.Errorf("%d entries allocated %d MiB", entries, n>>20)
	}
}
