package deflate64_test

import (
	"bytes"
	"fmt"
	"io"
	"log"

	"recursiveai.org/go/onearchive/deflate64"
)

func Example() {
	data := bytes.Repeat([]byte("a long run of text "), 10_000)
	packed, err := deflate64.Compress(nil, data, deflate64.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	plain, err := deflate64.Decompress(nil, packed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(bytes.Equal(plain, data), len(packed) < 100)
	// Output: true true
}

func ExampleNewWriter() {
	var packed bytes.Buffer
	w, err := deflate64.NewWriter(&packed, deflate64.BestCompression)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(w, "hello, hello, hello")
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	plain, err := io.ReadAll(deflate64.NewReader(&packed))
	fmt.Println(string(plain), err)
	// Output: hello, hello, hello <nil>
}

func ExampleWriter_Flush() {
	var packed bytes.Buffer
	w, _ := deflate64.NewWriter(&packed, deflate64.BestSpeed)
	fmt.Fprint(w, "so far")
	if err := w.Flush(); err != nil {
		log.Fatal(err)
	}
	r := deflate64.NewReader(&packed)
	buf := make([]byte, 6)
	_, err := io.ReadFull(r, buf)
	fmt.Println(string(buf), err)
	// Output: so far <nil>
}

func ExampleWriter_Reset() {
	w, _ := deflate64.NewWriter(io.Discard, deflate64.DefaultLevel)
	for _, s := range []string{"first", "second"} {
		var b bytes.Buffer
		w.Reset(&b)
		io.WriteString(w, s)
		if err := w.Close(); err != nil {
			log.Fatal(err)
		}
		plain, _ := deflate64.Decompress(nil, b.Bytes())
		fmt.Println(string(plain))
	}
	// Output:
	// first
	// second
}

func ExampleCompressBound() {
	src := []byte("abc")
	dst := make([]byte, 0, deflate64.CompressBound(len(src)))
	packed, _ := deflate64.Compress(dst, src, 6)
	fmt.Println(len(packed) <= cap(dst))
	// Output: true
}

func ExampleWithLimits() {
	packed, _ := deflate64.Compress(nil, make([]byte, 1<<20), 6)
	_, err := deflate64.Decompress(nil, packed, deflate64.WithLimits(deflate64.Limits{MaxTotalSize: 1000}))
	fmt.Println(err)
	// Output: deflate64: MaxTotalSize exceeded: 1001 is over the limit of 1000
}

func ExampleWithTrailingData() {
	packed, _ := deflate64.Compress(nil, []byte("data"), 6)
	packed = append(packed, "junk"...)
	plain, err := deflate64.Decompress(nil, packed, deflate64.WithTrailingData())
	fmt.Println(string(plain), err)
	// Output: data <nil>
}

func ExampleLengthSymbol() {
	symbol := deflate64.LengthSymbol(1000)
	base, extraBits := deflate64.LengthCode(symbol)
	fmt.Println(symbol, base, extraBits)

	symbol = deflate64.DistanceSymbol(50000)
	base, extraBits = deflate64.DistanceCode(symbol)
	fmt.Println(symbol, base, extraBits)
	// Output:
	// 285 3 16
	// 31 49153 14
}
