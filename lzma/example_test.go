package lzma_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"

	"recursiveai.org/go/onearchive/lzma"
)

// hello is "hello, hello, hello\n" as a .lzma file.
func hello() []byte {
	return []byte("\x5d\x00\x10\x00\x00\xff\xff\xff\xff\xff\xff\xff\xff\x00\x34\x19\x49\xee\x8d\xef\x8c\x87\x31\xf5\x79\x89\xbf\xff\xff\xdd\x24\x00\x00")
}

// chunks is the same as LZMA2 chunks: one stored chunk and the end byte.
var chunks = append([]byte{1, 0, 19}, "hello, hello, hello\n\x00"...)

func ExampleDecompress() {
	data, err := lzma.Decompress(nil, hello())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
	// Output: hello, hello, hello
}

func ExampleNewReader() {
	z := lzma.NewReader(bytes.NewReader(hello()))
	defer z.Close()
	if _, err := io.Copy(os.Stdout, z); err != nil {
		log.Fatal(err)
	}
	// Output: hello, hello, hello
}

// 7z and zip files store a bare stream with its five bytes of properties.
func ExampleDecompressRaw() {
	file := hello()
	properties, err := lzma.ParseProperties(file[:lzma.PropertiesSize])
	if err != nil {
		log.Fatal(err)
	}
	data, err := lzma.DecompressRaw(nil, file[13:], properties, -1)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
	// Output: hello, hello, hello
}

func ExampleNewRawReader() {
	file := hello()
	properties, err := lzma.ParseProperties(file[:lzma.PropertiesSize])
	if err != nil {
		log.Fatal(err)
	}
	z, err := lzma.NewRawReader(bytes.NewReader(file[13:]), properties, -1)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.Copy(os.Stdout, z); err != nil {
		log.Fatal(err)
	}
	// Output: hello, hello, hello
}

func ExampleNewLZMA2Reader() {
	z, err := lzma.NewLZMA2Reader(bytes.NewReader(chunks), lzma.DictionaryProperty(1<<16))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.Copy(os.Stdout, z); err != nil {
		log.Fatal(err)
	}
	// Output: hello, hello, hello
}

func ExampleDecompressLZMA2() {
	data, err := lzma.DecompressLZMA2(nil, chunks, 8)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
	// Output: hello, hello, hello
}

func ExampleWithLimits() {
	_, err := lzma.Decompress(nil, hello(), lzma.WithLimits(lzma.Limits{MaxTotalSize: 8}))
	fmt.Println(err)
	// Output: lzma: MaxTotalSize exceeded: 9 is over the limit of 8
}

func ExampleDictionarySize() {
	size, err := lzma.DictionarySize(23)
	fmt.Println(size, err)
	// Output: 12582912 <nil>
}

func ExampleReader_Header() {
	h, err := lzma.NewReader(bytes.NewReader(hello())).Header()
	fmt.Println(h.Properties.LC, h.Properties.DictionarySize, h.Size, err)
	// Output: 3 4096 -1 <nil>
}
