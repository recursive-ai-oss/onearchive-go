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

func ExampleCompress() {
	file, err := lzma.Compress(nil, []byte("hello, hello, hello\n"), lzma.DefaultPreset)
	if err != nil {
		log.Fatal(err)
	}
	data, err := lzma.Decompress(nil, file)
	fmt.Printf("%s%v\n", data, err)
	// Output:
	// hello, hello, hello
	// <nil>
}

func ExampleNewWriter() {
	var file bytes.Buffer
	z, err := lzma.NewWriter(&file, 9, lzma.WithExtreme())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(z, "hello\n"); err != nil {
		log.Fatal(err)
	}
	if err := z.Close(); err != nil {
		log.Fatal(err)
	}
	if _, err := io.Copy(os.Stdout, lzma.NewReader(&file)); err != nil {
		log.Fatal(err)
	}
	// Output: hello
}

func ExampleWithContentSize() {
	var file bytes.Buffer
	z, err := lzma.NewWriter(&file, 6, lzma.WithContentSize(10))
	if err != nil {
		log.Fatal(err)
	}
	io.WriteString(z, "hello\n")
	fmt.Println(z.Close())
	// Output: lzma: data does not match the declared size: 6 bytes written of 10
}

func ExampleCompressRaw() {
	data := []byte("hello\n")
	stream, properties, err := lzma.CompressRaw(nil, data, 6)
	if err != nil {
		log.Fatal(err)
	}
	back, err := lzma.DecompressRaw(nil, stream, properties, int64(len(data)))
	fmt.Printf("%s%v\n", back, err)
	// Output:
	// hello
	// <nil>
}

func ExampleNewRawWriter() {
	var stream bytes.Buffer
	z, err := lzma.NewRawWriter(&stream, 6, lzma.WithDictionarySize(1<<16))
	if err != nil {
		log.Fatal(err)
	}
	io.WriteString(z, "hello\n")
	if err := z.Close(); err != nil {
		log.Fatal(err)
	}
	properties, _ := z.Properties().Append(nil)
	fmt.Println(properties)
	// Output: [93 0 0 1 0]
}

func ExampleNewLZMA2Writer() {
	var chunks bytes.Buffer
	z, err := lzma.NewLZMA2Writer(&chunks, 6)
	if err != nil {
		log.Fatal(err)
	}
	io.WriteString(z, "first message\n")
	// What is out after a flush decodes without what follows.
	if err := z.Flush(); err != nil {
		log.Fatal(err)
	}
	io.WriteString(z, "second message\n")
	if err := z.Close(); err != nil {
		log.Fatal(err)
	}
	data, err := lzma.DecompressLZMA2(nil, chunks.Bytes(), z.Property())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
	// Output:
	// first message
	// second message
}

func ExampleCompressLZMA2() {
	// Pieces of 1 MiB are compressed on all processors.
	data := bytes.Repeat([]byte("hello\n"), 1<<20)
	chunks, property, err := lzma.CompressLZMA2(nil, data, 1, lzma.WithJobSize(1<<20))
	if err != nil {
		log.Fatal(err)
	}
	back, err := lzma.DecompressLZMA2(nil, chunks, property)
	fmt.Println(bytes.Equal(back, data), err)
	// Output: true <nil>
}

func ExampleResolveSettings() {
	s, err := lzma.ResolveSettings(9, lzma.WithProperties(4, 0, 2), lzma.WithMatchFinder(lzma.HashChain4),
		lzma.WithMode(lzma.ModeFast), lzma.WithNiceLength(32), lzma.WithDepth(8), lzma.WithEndMarker())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s.DictionarySize, s.LC, s.NiceLength, s.Depth, s.EndMarker)
	// Output: 67108864 4 32 8 true
}
