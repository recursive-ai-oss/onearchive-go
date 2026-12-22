package cfb

import (
	"bytes"
	"io"
	"testing"
)

// The range lock sector is 2 GiB into the file; moving it close to the start
// exercises the same steps on a small one. Each size puts it in another part.
func TestRangeLock(t *testing.T) {
	content := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(i + i>>9)
		}
		return b
	}
	for lock := range uint32(30) {
		var out bytes.Buffer
		w := NewWriter(&out, WithVersion(4))
		w.lock = lock
		for name, n := range map[string]int{"small": 100, "large": 40_000, "larger": 50_001} {
			if err := w.Root().Add(name, content(n)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		r, err := OpenBytes(out.Bytes())
		if err != nil {
			t.Fatalf("lock %d: %v", lock, err)
		}
		sectors := uint32(out.Len()/4096 - 1)
		if lock < sectors {
			if r.fat[lock] != endOfChain {
				t.Fatalf("lock %d: FAT entry %#x", lock, r.fat[lock])
			}
			if at := r.offset(lock); !bytes.Equal(out.Bytes()[at:at+4096], make([]byte, 4096)) {
				t.Fatalf("lock %d: the sector holds data", lock)
			}
		}
		for _, e := range r.Root().All() {
			s, err := e.Open()
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(s)
			if err != nil || !bytes.Equal(got, content(int(e.Size))) {
				t.Fatalf("lock %d: %s differs: %v", lock, e.Name, err)
			}
		}
	}
}
