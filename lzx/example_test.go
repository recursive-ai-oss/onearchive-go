package lzx_test

import (
	"fmt"

	"recursiveai.org/go/onearchive/lzx"
)

// stored is a frame that holds "Hello, LZX" in an uncompressed block.
var stored = []byte("\x00\x30\xa0\x00" + "\x01\x00\x00\x00\x01\x00\x00\x00\x01\x00\x00\x00" + "Hello, LZX")

func ExampleDecompress() {
	data, err := lzx.Decompress(nil, stored, 15, 10)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%s\n", data)
	// Output: Hello, LZX
}

func ExampleDecoder() {
	d, err := lzx.NewDecoder(15)
	if err != nil {
		panic(err)
	}
	// Each cabinet data block is one call; this stream has a single frame.
	data, used, err := d.DecodeFrame(nil, stored, 10)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%s: %d of %d bytes used, window 2^%d\n", data, used, len(stored), d.WindowBits())
	d.Reset()
	// Output: Hello, LZX: 26 of 26 bytes used, window 2^15
}

func ExampleWithLimits() {
	_, err := lzx.Decompress(nil, stored, 15, 10, lzx.WithLimits(lzx.Limits{MaxTotalSize: 9}))
	fmt.Println(err)
	// Output: lzx: MaxTotalSize exceeded: 10 is over the limit of 9
}

func ExampleUndoCallTranslation() {
	// A call at position 0 whose operand was made absolute by the compressor.
	frame := []byte("\xe8\x40\x00\x00\x00 and more")
	lzx.UndoCallTranslation(frame, 32768, 12000000)
	fmt.Printf("% x\n", frame[:5])
	// Output: e8 40 80 ff ff
}

func ExamplePositionSlots() {
	n, err := lzx.PositionSlots(lzx.MinWindowBits)
	if err != nil {
		fmt.Println(err)
		return
	}
	base, footerBits, _ := lzx.PositionSlot(n - 1)
	fmt.Println(n, base, footerBits)
	// Output: 30 24576 13
}
