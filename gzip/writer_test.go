package gzip_test

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/gzip"
)

func TestHeaderRoundTrip(t *testing.T) {
	h := gzip.Header{
		Name: "r\u00e9sum\u00e9.txt", Comment: "a comment", Extra: []byte{1, 2, 0, 0},
		ModTime: time.Unix(1_700_000_000, 0).UTC(), OS: gzip.OSNTFS, Text: true, HeaderCRC: true,
	}
	var buf bytes.Buffer
	z, _ := gzip.NewWriter(&buf, 9)
	z.Header = h
	z.Write([]byte("content"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	one, err := gzip.Compress(nil, []byte("content"), 9, gzip.WithHeader(h))
	if err != nil || !bytes.Equal(one, buf.Bytes()) {
		t.Fatal("one-shot differs from the Writer", err)
	}
	r := gzip.NewReader(&buf)
	got, err := r.Header()
	h.Flags, h.ExtraFlags = 0x1f, 2
	if err != nil || !reflect.DeepEqual(got, h) {
		t.Errorf("%+v, %v", got, err)
	}
	if out, err := io.ReadAll(r); err != nil || string(out) != "content" {
		t.Error(string(out), err)
	}
	// Reset goes back to the header the options gave.
	z.Reset(io.Discard)
	if !reflect.DeepEqual(z.Header, gzip.Header{OS: gzip.OSUnknown}) {
		t.Errorf("%+v", z.Header)
	}
}

func TestBadHeader(t *testing.T) {
	for _, h := range []gzip.Header{
		{Name: "a\x00b"}, {Comment: "\u0100"}, {Extra: make([]byte, 65536)},
	} {
		var buf bytes.Buffer
		z, _ := gzip.NewWriter(&buf, 6)
		z.Header = h
		if _, err := z.Write([]byte("x")); err == nil {
			t.Error("Write accepted", h.Name, h.Comment, len(h.Extra))
		}
		if err := z.Close(); err == nil || buf.Len() != 0 {
			t.Error("Close wrote a member")
		}
		if _, err := gzip.Compress(nil, nil, 6, gzip.WithHeader(h)); err == nil {
			t.Error("Compress accepted it")
		}
	}
}

func TestWriterLeavesOutputOpen(t *testing.T) {
	src := &struct {
		io.Writer
		io.Closer
	}{io.Discard, nil} // a nil Closer panics if used
	z, _ := gzip.NewWriter(src, 6)
	z.Write([]byte(strings.Repeat("x", 300_000)))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	z, _ := gzip.NewWriter(&buf, gzip.DefaultLevel)
	z.Name = "greeting.txt"
	io.WriteString(z, "hello")
	z.Close()
	r := gzip.NewReader(&buf)
	h, _ := r.Header()
	out, _ := io.ReadAll(r)
	fmt.Printf("%s: %s\n", h.Name, out)
	// Output: greeting.txt: hello
}

// Members written one after another read back as one stream.
func ExampleWriter_Reset() {
	var buf bytes.Buffer
	z, _ := gzip.NewWriter(&buf, gzip.DefaultLevel)
	for i, part := range []string{"one, ", "two"} {
		if i > 0 {
			z.Reset(&buf)
		}
		io.WriteString(z, part)
		z.Close()
	}
	out, _ := gzip.Decompress(nil, buf.Bytes())
	fmt.Println(string(out))
	// Output: one, two
}

func ExampleCompress() {
	packed, _ := gzip.Compress(nil, []byte("hello"), gzip.DefaultLevel)
	out, err := gzip.Decompress(nil, packed)
	fmt.Println(string(out), err)
	// Output: hello <nil>
}
