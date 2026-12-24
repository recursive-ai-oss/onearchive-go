package sevenzip

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"testing"
)

// Each folder claims its own PPMd model. Reading many small ones must not
// allocate, or keep, a model for each, whether they are read to the end or not.
func TestManyPPMdFolders(t *testing.T) {
	const memory, folders = 64 << 20, 40
	var items []item
	for i := range folders {
		items = append(items, item{Header{Name: fmt.Sprint(i)}, []byte("hello, hello, hello")})
	}
	archive := build(t, items, WithoutSolid(), WithMethod(PPMd), WithPPMd(16, memory))

	for _, partly := range []bool{false, true} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		r, err := OpenBytes(archive)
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
			if partly {
				_, err = io.ReadFull(rc, make([]byte, 3))
			} else {
				var got []byte
				if got, err = io.ReadAll(rc); !bytes.Equal(got, items[0].data) {
					t.Fatalf("%s: read %q, %v", e.Name, got, err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := rc.Close(); err != nil {
				t.Fatal(err)
			}
		}
		runtime.ReadMemStats(&after)
		// Partly read folders stay open for what may follow, a few at a time.
		if n := after.TotalAlloc - before.TotalAlloc; n > (maxIdle+3)*memory {
			t.Errorf("partly %v: %d folders allocated %d MiB", partly, folders, n>>20)
		}
	}
}
