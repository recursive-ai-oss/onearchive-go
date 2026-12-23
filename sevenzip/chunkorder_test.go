package sevenzip

import (
	"bytes"
	"encoding/hex"
	"hash/crc32"
	"io"
	"strings"
	"testing"
)

// Written by github.com/ulikunitz/xz v0.5.18, an LZMA2 Writer2 with a 4 KiB
// dictionary flushed after text, 64 bytes that do not compress, text, those
// bytes again and text. Its chunks are e0, 02, 80, 80, 80: LZMA chunks that
// follow a stored chunk without resetting the state.
func TestStoredChunkThenNoReset(t *testing.T) {
	packed, err := hex.DecodeString("e000b300325d003a1a08ce76c7e5e9d60734c3d10ebfce55e1aabde0e48f9801dd8de507549e65255f273a6a7eb4d34903a1" +
		"a5d5637dd1d80002003f3c5e81b40c5ec68e04a3406c97d63cfbdc53ae88371a125121b5956143c0ee2d55fb638c77fee0b6" +
		"f5f9275faf297e2c97df5404f33bd406620b5821cf68259c8000b3000600ba51cfb08c0080003f000500dcc0ce20008000b3" +
		"000500de7c9a000000")
	if err != nil {
		t.Fatal(err)
	}
	text := []byte(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 4))
	noise := make([]byte, 64)
	x := uint32(1)
	for i := range noise {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	want := bytes.Join([][]byte{text, noise, text, noise, text}, nil)
	// As oneFolder, with the CRC-32 of the file.
	size := int64(len(want))
	w := &Writer{packs: []int64{int64(len(packed))}, files: []wfile{{name: []byte{'a', 0}}}}
	w.folders = []wfolder{{coders: []Coder{{Method: LZMA2, Properties: []byte{0}}},
		unpack: []int64{size}, sizes: []int64{size}, crcs: []uint32{crc32.ChecksumIEEE(want)}}}
	archive := wrap(packed, w.header())
	r, err := OpenBytes(archive)
	if err != nil {
		t.Fatal(err)
	}
	for e := range r.Entries() {
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes, %v", len(got), err)
		}
	}
}
