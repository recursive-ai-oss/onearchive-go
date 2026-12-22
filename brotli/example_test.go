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

func ExampleCompress() {
	data := bytes.Repeat([]byte("Brotli! "), 1000)
	small, err := brotli.Compress(nil, data, brotli.DefaultQuality)
	if err != nil {
		fmt.Println(err)
		return
	}
	back, err := brotli.Decompress(nil, small)
	fmt.Println(len(small) < 100, bytes.Equal(back, data), err)
	// Output: true true <nil>
}

func ExampleNewWriter() {
	var compressed bytes.Buffer
	w, err := brotli.NewWriter(&compressed, 5)
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := io.WriteString(w, "Hello, Brotli!"); err != nil {
		fmt.Println(err)
	}
	// Close writes the end of the stream.
	if err := w.Close(); err != nil {
		fmt.Println(err)
	}
	data, err := brotli.Decompress(nil, compressed.Bytes())
	fmt.Printf("%s %v\n", data, err)
	// Output: Hello, Brotli! <nil>
}

func ExampleWriter_Flush() {
	pr, pw := io.Pipe()
	go func() {
		w, _ := brotli.NewWriter(pw, 4)
		io.WriteString(w, "first message")
		// The reader can have everything written so far.
		w.Flush()
		w.Close()
		pw.Close()
	}()
	r := brotli.NewReader(pr)
	buf := make([]byte, len("first message"))
	if _, err := io.ReadFull(r, buf); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(buf))
	io.Copy(io.Discard, r)
	// Output: first message
}

func ExampleWithWindowBits() {
	small, _ := brotli.Compress(nil, []byte("abc"), 11, brotli.WithWindowBits(16))
	_, err := brotli.Decompress(nil, small,
		brotli.WithLimits(brotli.Limits{MaxWindowSize: 1<<16 - 16}))
	fmt.Println(err)
	// Output: <nil>
}

func ExampleWithMode() {
	text := []byte("Grüße aus Köln, où l'été est très agréable.")
	small, _ := brotli.Compress(nil, text, 11, brotli.WithMode(brotli.ModeText))
	back, _ := brotli.Decompress(nil, small)
	fmt.Println(string(back))
	// Output: Grüße aus Köln, où l'été est très agréable.
}

func ExampleWithSizeHint() {
	// A stream known to be short declares a window to match, so that its
	// decoder needs less memory.
	var compressed bytes.Buffer
	w, _ := brotli.NewWriter(&compressed, 5, brotli.WithSizeHint(100))
	io.WriteString(w, "short")
	w.Close()
	_, err := brotli.Decompress(nil, compressed.Bytes(),
		brotli.WithLimits(brotli.Limits{MaxWindowSize: 1008}))
	fmt.Println(err)
	// Output: <nil>
}

func ExampleCompressBound() {
	data := []byte("abc")
	dst := make([]byte, 0, brotli.CompressBound(len(data)))
	out, _ := brotli.Compress(dst, data, 1)
	fmt.Println(&out[0] == &dst[:1][0])
	// Output: true
}
