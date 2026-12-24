package lzma_test

import (
	"bytes"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
)

// The literal tables of the widest properties are 6 MiB. A short stream that
// asks for them must not cost that, however many streams there are.
func TestWidePropertiesSetUp(t *testing.T) {
	content := []byte("hello, hello, hello")
	file, err := lzma.Compress(nil, content, 6, lzma.WithProperties(8, 4, 2))
	if err != nil {
		t.Fatal(err)
	}
	const streams = 50
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range streams {
		// A reader of its own, as each entry of an archive has.
		got, err := io.ReadAll(lzma.NewReader(bytes.NewReader(file)))
		if err != nil || !bytes.Equal(got, content) {
			t.Fatalf("%q, %v", got, err)
		}
	}
	runtime.ReadMemStats(&after)
	if n := (after.TotalAlloc - before.TotalAlloc) / streams; n > 512<<10 {
		t.Errorf("%d KiB allocated for each stream of %d bytes", n>>10, len(content))
	}
}

// Contexts set up as they are met must give the content the tables set up
// together would.
func TestWidePropertiesRoundTrip(t *testing.T) {
	in := make([]byte, 200_000)
	rand.NewChaCha8([32]byte{2}).Read(in[:50_000])
	for i := 50_000; i < len(in); i++ {
		in[i] = byte(i%251) ^ in[i%50_000]&3
	}
	for _, p := range [][2]int{{8, 4}, {8, 0}, {1, 4}, {5, 0}, {4, 0}, {0, 0}} {
		file, err := lzma.Compress(nil, in, 6, lzma.WithProperties(p[0], p[1], 2))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := lzma.Decompress(nil, file); err != nil || !bytes.Equal(got, in) {
			t.Fatalf("lc %d, lp %d: %d bytes, %v", p[0], p[1], len(got), err)
		}
	}
}
