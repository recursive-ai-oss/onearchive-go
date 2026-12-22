package lzip_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"recursiveai.org/go/onearchive/lzip"
)

func ExampleCompress() {
	data := []byte(strings.Repeat("onearchive ", 1000))
	packed, err := lzip.Compress(nil, data, lzip.DefaultLevel)
	if err != nil {
		panic(err)
	}
	plain, err := lzip.Decompress(nil, packed)
	fmt.Println(len(packed) < 100, bytes.Equal(plain, data), err)
	// Output: true true <nil>
}

func ExampleDecompress() {
	packed, _ := lzip.Compress(nil, []byte("hello"), 9)
	plain, err := lzip.Decompress(nil, packed, lzip.WithLimits(lzip.Limits{MaxTotalSize: 1 << 20}))
	fmt.Printf("%s %v\n", plain, err)
	// Output: hello <nil>
}

func ExampleNewWriter() {
	var out bytes.Buffer
	w, err := lzip.NewWriter(&out, 9, lzip.WithDictionarySize(1<<16), lzip.WithMatchLength(64))
	if err != nil {
		panic(err)
	}
	io.WriteString(w, "written in pieces, ")
	io.WriteString(w, "read in one go")
	if err := w.Close(); err != nil {
		panic(err)
	}
	plain, err := io.ReadAll(lzip.NewReader(&out))
	fmt.Printf("%s %v\n", plain, err)
	// Output: written in pieces, read in one go <nil>
}

func ExampleNewReader() {
	first, _ := lzip.Compress(nil, []byte("two "), 6)
	both, _ := lzip.Compress(first, []byte("members"), 6)
	plain, err := io.ReadAll(lzip.NewReader(bytes.NewReader(both)))
	fmt.Printf("%s %v\n", plain, err)
	// Output: two members <nil>
}

func ExampleWithMemberSize() {
	data := make([]byte, 3<<20)
	packed, err := lzip.Compress(nil, data, 6, lzip.WithMemberSize(1<<20))
	if err != nil {
		panic(err)
	}
	plain, err := lzip.Decompress(nil, packed)
	fmt.Println(len(plain), err)
	// Output: 3145728 <nil>
}

func ExampleWithTrailingData() {
	packed, _ := lzip.Compress(nil, []byte("payload"), 6)
	r := lzip.NewReader(strings.NewReader(string(packed)+"next record"), lzip.WithTrailingData())
	plain, err := io.ReadAll(r)
	fmt.Printf("%s|%s %v\n", plain, r.Buffered(), err)
	// Output: payload|next record <nil>
}

func ExampleDictionaryByte() {
	code, err := lzip.DictionaryByte(320 << 10)
	if err != nil {
		panic(err)
	}
	size, _ := lzip.DictionarySize(code)
	fmt.Printf("%#02x %d\n", code, size)
	// Output: 0xd3 327680
}

func ExampleWithoutVerification() {
	packed, _ := lzip.Compress(nil, []byte("hello"), 6)
	packed[len(packed)-20] ^= 1 // the CRC-32 of the trailer
	_, err := lzip.Decompress(nil, packed)
	fmt.Println(errors.Is(err, lzip.ErrChecksum))
	plain, err := lzip.Decompress(nil, packed, lzip.WithoutVerification())
	fmt.Printf("%s %v\n", plain, err)
	// Output:
	// true
	// hello <nil>
}
