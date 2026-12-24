package cab_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/cab"
)

// shared is a cabinet of n folders that all name the data blocks of the first,
// and one file of one byte in each.
func shared(n int, first folder) []byte {
	folders, files := []folder{first}, []file{{name: "f", size: 1}}
	for i := 1; i < n; i++ {
		folders = append(folders, folder{method: first.method})
		files = append(files, file{name: "f", size: 1, folder: uint16(i)})
	}
	b := build(folders, files)
	for i := 1; i < n; i++ {
		copy(b[36+8*i:], b[36:36+6]) // the offset and number of blocks
	}
	return b
}

// A block that takes long to decode for what it holds: passing over it again
// and again is bounded by the compressed bytes, not by the content.
func TestCompressedDataPassedOverIsCounted(t *testing.T) {
	data := []byte("CK")
	for len(data) < 30_000 {
		data = append(data, 0, 0, 0, 0xFF, 0xFF) // an empty stored block
	}
	data = append(data, 1, 1, 0, 0xFE, 0xFF, 'x')
	slow := folder{method: 1, blocks: []block{{data, 1}}}
	archive := shared(100, slow)
	limit := cab.WithLimits(cab.Limits{MaxTotalSize: 1 << 24})
	_, err := cab.OpenBytes(archive, limit)
	var l *cab.LimitError
	if !errors.As(err, &l) || l.Limit != "MaxTotalSize" {
		t.Fatalf("got %v, want MaxTotalSize", err)
	}
	// Four times the cabinet's length is free.
	if err := read(shared(4, slow), limit); err != nil {
		t.Errorf("four passes: %v", err)
	}
	// A block that declares no content, or too much, ends the count.
	for _, size := range []int{0, 40_000} {
		slow.blocks[0].size = size
		if _, err := cab.OpenBytes(shared(100, slow), limit); err != nil {
			t.Errorf("a block of %d bytes of content: %v", size, err)
		}
	}
}

type tally struct {
	r *bytes.Reader
	n int
}

func (c *tally) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

// Files that start past a folder's damaged block must not each decode the
// folder up to it.
func TestDamagedFolderIsDecodedOnce(t *testing.T) {
	content := text(8 * 32768)
	damaged := stored(content, 32768)
	damaged.blocks[6].size--
	var files []file
	for i := range 500 {
		files = append(files, file{name: "f", offset: 7*32768 + i, size: 1})
	}
	archive := build([]folder{damaged}, files)
	source := &tally{r: bytes.NewReader(archive)}
	r, err := cab.NewReader(source, int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	source.n = 0
	for _, e := range entries(t, r) {
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, rc)
		rc.Close()
		if n != 0 || !errors.Is(err, cab.ErrFormat) {
			t.Fatalf("%d bytes, %v", n, err)
		}
		if _, err := e.Append(nil); !errors.Is(err, cab.ErrFormat) {
			t.Fatalf("Append: %v", err)
		}
	}
	if source.n > len(archive) {
		t.Errorf("%d bytes read of a cabinet of %d", source.n, len(archive))
	}
}
