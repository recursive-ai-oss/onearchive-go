package bzip2_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"strings"

	"recursiveai.org/go/onearchive/bzip2"
)

func Example() {
	text := []byte(strings.Repeat("to be or not to be. ", 100))
	packed, err := bzip2.Compress(nil, text, bzip2.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	plain, err := bzip2.Decompress(nil, packed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(bytes.Equal(plain, text), len(packed) < 100)
	// Output: true true
}

func ExampleNewWriter() {
	var packed bytes.Buffer
	w, err := bzip2.NewWriter(&packed, bzip2.BestSpeed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(w, "hello, hello, hello")
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	plain, err := io.ReadAll(bzip2.NewReader(&packed))
	fmt.Println(string(plain), err)
	// Output: hello, hello, hello <nil>
}

func ExampleWriter_Reset() {
	w, err := bzip2.NewWriter(io.Discard, bzip2.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range []string{"first", "second"} {
		var b bytes.Buffer
		w.Reset(&b)
		io.WriteString(w, s)
		if err := w.Close(); err != nil {
			log.Fatal(err)
		}
		plain, _ := bzip2.Decompress(nil, b.Bytes())
		fmt.Println(string(plain))
	}
	// Output:
	// first
	// second
}

func ExampleWithMaxCodeLength() {
	packed, err := bzip2.Compress(nil, []byte("short codes"), 9, bzip2.WithMaxCodeLength(12))
	if err != nil {
		log.Fatal(err)
	}
	plain, err := bzip2.Decompress(nil, packed)
	fmt.Println(string(plain), err)
	// Output: short codes <nil>
}

func ExampleWithLimits() {
	packed, _ := bzip2.Compress(nil, make([]byte, 1<<20), 9)
	_, err := bzip2.Decompress(nil, packed, bzip2.WithLimits(bzip2.Limits{MaxTotalSize: 1000}))
	fmt.Println(err)
	// Output: bzip2: MaxTotalSize exceeded: 1001 is over the limit of 1000
}

func ExampleWithoutChecksum() {
	packed, _ := bzip2.Compress(nil, []byte("unchecked"), 9)
	packed[len(packed)-3] ^= 1 // damage the stream CRC
	_, err := bzip2.Decompress(nil, packed)
	fmt.Println(err != nil)
	plain, err := bzip2.Decompress(nil, packed, bzip2.WithoutChecksum())
	fmt.Println(string(plain), err)
	// Output:
	// true
	// unchecked <nil>
}

func ExampleWithTrailingData() {
	packed, _ := bzip2.Compress(nil, []byte("data"), 9)
	packed = append(packed, "junk"...)
	plain, err := bzip2.Decompress(nil, packed, bzip2.WithTrailingData())
	fmt.Println(string(plain), err)
	// Output: data <nil>
}

func ExampleWithSingleStream() {
	two, _ := bzip2.Compress(nil, []byte("one"), 9)
	two, _ = bzip2.Compress(two, []byte("two"), 9)

	r := bzip2.NewReader(bytes.NewReader(two), bzip2.WithSingleStream())
	for {
		plain, err := io.ReadAll(r)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(plain))
		if err := r.Next(); err == io.EOF {
			break
		} else if err != nil {
			log.Fatal(err)
		}
	}
	// Output:
	// one
	// two
}
