package zlib_test

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/zlib"
)

type sink struct {
	bytes.Buffer
	closed bool
}

func (s *sink) Close() error { s.closed = true; return nil }

func TestWriterLeavesOutputOpen(t *testing.T) {
	var out sink
	z, _ := zlib.NewWriter(&out, 6)
	z.Write([]byte("hello"))
	if err := z.Close(); err != nil || out.closed {
		t.Fatal(err, out.closed)
	}
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	z, _ := zlib.NewWriter(&buf, zlib.BestSpeed)
	io.WriteString(z, "hello")
	z.Close()
	out, err := zlib.Decompress(nil, buf.Bytes())
	fmt.Println(string(out), err)
	// Output: hello <nil>
}

func ExampleCompress() {
	dict := []byte("say hello")
	packed, _ := zlib.Compress(nil, []byte("hello"), zlib.DefaultLevel, zlib.WithWriterDictionary(dict))
	out, err := zlib.Decompress(nil, packed, zlib.WithDictionary(dict))
	fmt.Println(string(out), err)
	// Output: hello <nil>
}
