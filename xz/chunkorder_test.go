package xz

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"strings"
	"testing"
	"testing/iotest"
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
	// The same chunks as an .xz stream with a CRC32 check.
	sum := func(b, of []byte) []byte { return binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(of)) }
	stream := []byte("\xfd7zXZ\x00\x00\x01")
	stream = sum(stream, stream[6:8])
	block := []byte{2, 0, 0x21, 1, 0, 0, 0, 0} // one filter, LZMA2, 4 KiB
	stream = sum(append(stream, block...), block)
	stream = append(append(stream, packed...), make([]byte, -len(packed)&3)...)
	stream = sum(stream, want)
	index := binary.AppendUvarint([]byte{0, 1}, uint64(12+len(packed)+4))
	index = binary.AppendUvarint(index, uint64(len(want)))
	index = append(index, make([]byte, -len(index)&3)...)
	index = sum(index, index)
	stream = append(stream, index...)
	footer := binary.LittleEndian.AppendUint32(nil, uint32(len(index)/4-1))
	footer = append(footer, 0, 1)
	stream = append(append(sum(stream, footer), footer...), 'Y', 'Z')

	whole, err := Decompress(nil, stream)
	if err != nil || !bytes.Equal(whole, want) {
		t.Errorf("one call: %d bytes, %v", len(whole), err)
	}
	pieces, err := io.ReadAll(NewReader(iotest.OneByteReader(bytes.NewReader(stream))))
	if err != nil || !bytes.Equal(pieces, want) {
		t.Errorf("stream: %d bytes, %v", len(pieces), err)
	}
}
