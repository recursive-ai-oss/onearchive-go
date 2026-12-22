package checksum_test

import (
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"hash/crc64"
	"io"

	"recursiveai.org/go/onearchive/checksum"
)

func ExampleXXH32() {
	fmt.Printf("%08x\n", checksum.XXH32(nil, 0))
	// Output: 02cc5d05
}

func ExampleXXH64() {
	fmt.Printf("%016x\n", checksum.XXH64(nil, 0))
	// Output: ef46db3751d8e999
}

func ExampleNewXXH32() {
	h := checksum.NewXXH32(0)
	io.WriteString(h, "hello, ")
	io.WriteString(h, "world")
	fmt.Println(h.Sum32() == checksum.XXH32([]byte("hello, world"), 0))
	// Output: true
}

func ExampleNewXXH64() {
	h := checksum.NewXXH64(7)
	io.WriteString(h, "hello, ")
	io.WriteString(h, "world")
	fmt.Println(h.Sum64() == checksum.XXH64([]byte("hello, world"), 7))
	// Output: true
}

func ExampleCombineCRC32() {
	a, b := []byte("hello, "), []byte("world")
	sum, err := checksum.CombineCRC32(crc32.ChecksumIEEE(a), crc32.ChecksumIEEE(b), int64(len(b)))
	fmt.Println(sum == crc32.ChecksumIEEE([]byte("hello, world")), err)
	// Output: true <nil>
}

func ExampleCombineCRC32C() {
	table := crc32.MakeTable(crc32.Castagnoli)
	a, b := []byte("12345"), []byte("6789")
	sum, err := checksum.CombineCRC32C(crc32.Checksum(a, table), crc32.Checksum(b, table), int64(len(b)))
	fmt.Printf("%08x %v\n", sum, err)
	// Output: e3069283 <nil>
}

func ExampleCombineCRC64() {
	table := crc64.MakeTable(crc64.ECMA)
	a, b := []byte("12345"), []byte("6789")
	sum, err := checksum.CombineCRC64(crc64.Checksum(a, table), crc64.Checksum(b, table), int64(len(b)))
	fmt.Printf("%016x %v\n", sum, err)
	// Output: 995dc9bbdf1939fa <nil>
}

func ExampleUpdateAdler32() {
	sum := adler32.Checksum([]byte("12345"))
	fmt.Printf("%08x\n", checksum.UpdateAdler32(sum, []byte("6789")))
	// Output: 091e01de
}
