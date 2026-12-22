package brotli_test

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"recursiveai.org/go/onearchive/brotli"
)

// compressed is the output of the brotli tool for "Hello, hello, Brotli!".
var compressed = []byte("\x0f\x0a\x80Hello, hello, Brotli!\x03")

func ExampleDecompress() {
	data, err := brotli.Decompress(nil, compressed,
		brotli.WithLimits(brotli.Limits{MaxTotalSize: 1 << 20}))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(data))
	// Output: Hello, hello, Brotli!
}

func ExampleNewReader() {
	r := brotli.NewReader(bytes.NewReader(compressed))
	defer r.Close()
	if _, err := io.Copy(os.Stdout, r); err != nil {
		fmt.Println(err)
	}
	// Output: Hello, hello, Brotli!
}

func ExampleWithTrailingData() {
	src := append(bytes.Clone(compressed), "next"...)
	r := brotli.NewReader(bytes.NewReader(src), brotli.WithTrailingData())
	data, err := io.ReadAll(r)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s | %d compressed bytes, then %q\n", data, r.InputOffset(), r.Buffered())
	// Output: Hello, hello, Brotli! | 25 compressed bytes, then "next"
}
