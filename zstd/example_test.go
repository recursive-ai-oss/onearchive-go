package zstd_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"recursiveai.org/go/onearchive/zstd"
)

// A frame of "hello, hello, hello, hello\n", and a skippable frame.
var (
	hello = []byte{
		0x28, 0xb5, 0x2f, 0xfd, 0x04, 0x58, 0x75, 0x00, 0x00, 0x40, 0x68, 0x65,
		0x6c, 0x6c, 0x6f, 0x2c, 0x20, 0x0a, 0x01, 0x00, 0x4a, 0x8a, 0x11, 0xf0,
		0x97, 0x7b, 0x2a,
	}
	note = []byte{0x50, 0x2a, 0x4d, 0x18, 4, 0, 0, 0, 'n', 'o', 't', 'e'}
)

func ExampleDecompress() {
	out, err := zstd.Decompress(nil, hello)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s", out)
	// Output: hello, hello, hello, hello
}

func ExampleNewReader() {
	z := zstd.NewReader(bytes.NewReader(hello))
	defer z.Close()
	if _, err := io.Copy(os.Stdout, z); err != nil {
		fmt.Println(err)
	}
	// Output: hello, hello, hello, hello
}

func ExampleParseHeader() {
	h, err := zstd.ParseHeader(hello)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(h.WindowSize, h.ContentSize, h.Checksum)
	// Output: 2097152 -1 true
}

func ExampleWithLimits() {
	_, err := zstd.Decompress(nil, hello, zstd.WithLimits(zstd.Limits{MaxTotalSize: 10}))
	fmt.Println(errors.Is(err, zstd.ErrLimit))
	// Output: true
}

func ExampleWithoutChecksum() {
	damaged := bytes.Clone(hello)
	damaged[len(damaged)-1] ^= 1
	_, err := zstd.Decompress(nil, damaged)
	fmt.Println(errors.Is(err, zstd.ErrChecksum))
	out, err := zstd.Decompress(nil, damaged, zstd.WithoutChecksum())
	fmt.Println(len(out), err)
	// Output:
	// true
	// 27 <nil>
}

func ExampleWithSkippableHandler() {
	handle := func(variant int, data []byte) error {
		fmt.Printf("%d: %s\n", variant, data)
		return nil
	}
	_, err := zstd.Decompress(nil, note, zstd.WithSkippableHandler(handle), zstd.WithMaxSkippableSize(64))
	if err != nil {
		fmt.Println(err)
	}
	// Output: 0: note
}

func ExampleNewDictionary() {
	d, err := zstd.NewDictionary([]byte("hello, world"), 7)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(d.ID(), d.HasEntropyTables())
	// A frame that names no dictionary decodes with or without one.
	out, _ := zstd.Decompress(nil, hello, zstd.WithDictionary(d))
	fmt.Printf("%s", out)
	// Output:
	// 7 false
	// hello, hello, hello, hello
}

func ExampleParseDictionary() {
	data, err := os.ReadFile("testdata/records.dict")
	if err != nil {
		fmt.Println(err)
		return
	}
	d, err := zstd.ParseDictionary(data)
	if err != nil {
		fmt.Println(err)
		return
	}
	frame, _ := os.ReadFile("testdata/record.zst")
	out, err := zstd.Decompress(nil, frame, zstd.WithDictionaries(d))
	fmt.Println(d.ID(), len(out), err)
	// Output: 40000 98 <nil>
}
