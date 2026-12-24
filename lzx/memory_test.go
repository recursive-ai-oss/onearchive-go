package lzx_test

import (
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive/lzx"
)

// A decoder's history grows with what it decodes: a cabinet may hold many
// short folders, each declaring the largest window.
func TestShortStreamHistory(t *testing.T) {
	// One uncompressed block of three bytes: no call translation, block type
	// 3, size 3, padding to 16 bits, three repeated distances, the bytes and
	// their pad byte ([MS-PATCH] 2.3).
	stream := []byte{
		0x00, 0x30, 0x30, 0x00,
		1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0,
		'a', 'b', 'c', 0,
	}
	const streams = 50
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range streams {
		d, err := lzx.NewDecoder(lzx.MaxWindowBits)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := d.DecodeFrame(nil, stream, 3)
		if err != nil || string(got) != "abc" {
			t.Fatalf("%q, %v", got, err)
		}
	}
	runtime.ReadMemStats(&after)
	if n := (after.TotalAlloc - before.TotalAlloc) / streams; n > 256<<10 {
		t.Errorf("%d KiB allocated for each stream of 3 bytes", n>>10)
	}
}
