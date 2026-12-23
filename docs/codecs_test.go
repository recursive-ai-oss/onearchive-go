package docs_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"

	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/zstd"
)

func Example_buffers() {
	data := bytes.Repeat([]byte("compress me. "), 1000)

	packed, err := zstd.Compress(nil, data, zstd.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	unpacked, err := zstd.Decompress(nil, packed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(data), len(packed) < 100, bytes.Equal(data, unpacked))
	// Output: 13000 true true
}

func Example_streams() {
	var packed bytes.Buffer
	w, err := gzip.NewWriter(&packed, gzip.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(w, "hello, stream\n"); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	r := gzip.NewReader(&packed)
	if _, err := io.Copy(os.Stdout, r); err != nil {
		log.Fatal(err)
	}
	if err := r.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: hello, stream
}

func Example_unlimited() {
	packed, err := flate.Compress(nil, []byte("a message"), flate.DefaultLevel)
	check(err)
	conn := bytes.NewReader(packed)

	r := flate.NewReader(conn,
		flate.WithLimits(flate.Limits{MaxTotalSize: flate.Unlimited}))

	data, err := io.ReadAll(r)
	check(err)
	fmt.Printf("%s\n", data)
	// Output: a message
}
