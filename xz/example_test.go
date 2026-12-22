package xz_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"

	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/xz"
)

func ExampleCompress() {
	data := []byte(strings.Repeat("onearchive ", 1000))
	packed, err := xz.Compress(nil, data, lzma.DefaultPreset)
	if err != nil {
		panic(err)
	}
	plain, err := xz.Decompress(nil, packed)
	fmt.Println(len(packed) < 200, bytes.Equal(plain, data), err)
	// Output: true true <nil>
}

func ExampleDecompress() {
	packed, _ := xz.Compress(nil, []byte("hello"), 6)
	plain, err := xz.Decompress(nil, packed, xz.WithLimits(xz.Limits{MaxTotalSize: 1 << 20}))
	fmt.Printf("%s %v\n", plain, err)
	// Output: hello <nil>
}

func ExampleNewWriter() {
	var out bytes.Buffer
	w, err := xz.NewWriter(&out, 9, xz.WithLZMA(lzma.WithExtreme()), xz.WithCheck(xz.CheckSHA256))
	if err != nil {
		panic(err)
	}
	io.WriteString(w, "written in pieces, ")
	io.WriteString(w, "read in one go")
	if err := w.Close(); err != nil {
		panic(err)
	}
	r := xz.NewReader(&out)
	plain, err := io.ReadAll(r)
	check, _ := r.Check()
	fmt.Printf("%s (%v) %v\n", plain, check, err)
	// Output: written in pieces, read in one go (SHA-256) <nil>
}

func ExampleNewReader() {
	first, _ := xz.Compress(nil, []byte("two "), 6)
	both, _ := xz.Compress(first, []byte("streams"), 6)
	plain, err := io.ReadAll(xz.NewReader(bytes.NewReader(both)))
	fmt.Printf("%s %v\n", plain, err)
	// Output: two streams <nil>
}

func ExampleWithBlockSize() {
	data := make([]byte, 3<<20)
	packed, err := xz.Compress(nil, data, 6, xz.WithBlockSize(1<<20))
	if err != nil {
		panic(err)
	}
	plain, err := xz.Decompress(nil, packed)
	fmt.Println(len(plain), err)
	// Output: 3145728 <nil>
}

func ExampleWithFilters() {
	// Machine code packs better behind the branch converter of its processor.
	code := bytes.Repeat([]byte{0xE8, 0x10, 0, 0, 0, 0x90}, 100)
	packed, err := xz.Compress(nil, code, 6, xz.WithFilters(xz.Filter{Arch: filter.X86}))
	if err != nil {
		panic(err)
	}
	plain, err := xz.Decompress(nil, packed)
	fmt.Println(bytes.Equal(plain, code), err)
	// Output: true <nil>
}

func ExampleWithTrailingData() {
	packed, _ := xz.Compress(nil, []byte("payload"), 6)
	r := xz.NewReader(strings.NewReader(string(packed)+"next record"), xz.WithTrailingData())
	plain, err := io.ReadAll(r)
	fmt.Printf("%s|%s %v\n", plain, r.Buffered(), err)
	// Output: payload|next record <nil>
}

func ExampleWriter_Flush() {
	var out bytes.Buffer
	w, err := xz.NewWriter(&out, 6)
	if err != nil {
		panic(err)
	}
	io.WriteString(w, "first message")
	if err := w.Flush(); err != nil {
		panic(err)
	}
	// What is flushed can be read before the stream has ended.
	got := make([]byte, 13)
	_, err = io.ReadFull(xz.NewReader(bytes.NewReader(out.Bytes())), got)
	fmt.Printf("%s %v\n", got, err)
	w.Close()
	// Output: first message <nil>
}

func ExampleWithoutVerification() {
	packed, _ := xz.Compress(nil, []byte("hello"), 6)
	packed[bytes.Index(packed, []byte("hello"))] = 'j' // stored as it is
	_, err := xz.Decompress(nil, packed)
	fmt.Println(errors.Is(err, xz.ErrChecksum))
	plain, err := xz.Decompress(nil, packed, xz.WithoutVerification())
	fmt.Printf("%s %v\n", plain, err)
	// Output:
	// true
	// jello <nil>
}

func ExampleWithUnsupportedChecks() {
	packed, _ := xz.Compress(nil, []byte("hello"), 6, xz.WithCheck(xz.CheckCRC32))
	// Give the stream check 2, which the format reserves, in its header and
	// its footer.
	packed[7] = 2
	binary.LittleEndian.PutUint32(packed[8:], crc32.ChecksumIEEE(packed[6:8]))
	end := len(packed)
	packed[end-3] = 2
	binary.LittleEndian.PutUint32(packed[end-12:], crc32.ChecksumIEEE(packed[end-8:end-2]))

	_, err := xz.Decompress(nil, packed)
	fmt.Println(errors.Is(err, xz.ErrUnsupported))
	plain, err := xz.Decompress(nil, packed, xz.WithUnsupportedChecks())
	fmt.Printf("%s %v\n", plain, err)
	// Output:
	// true
	// hello <nil>
}
