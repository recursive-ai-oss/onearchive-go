package flate_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/flate"
)

// hello is "hello hello hello\n" as written by zlib.
var hello = []byte{0xcb, 0x48, 0xcd, 0xc9, 0xc9, 0x57, 0xc8, 0x40, 0x90, 0x5c, 0x00}

func TestCrafted(t *testing.T) {
	for name, in := range map[string][]byte{
		"block type 3":          {0x07},
		"stored length":         {0x01, 0x01, 0x00, 0x00, 0x00},
		"distance before start": {0x03, 0x02, 0x00},
		"too many distances":    {0x05, 0x1e, 0x00},
		"trailing byte":         append(bytes.Clone(hello), 0),
	} {
		_, err := flate.Decompress(nil, in)
		_, rerr := io.ReadAll(flate.NewReader(bytes.NewReader(in)))
		for _, e := range []error{err, rerr} {
			var fe *flate.FormatError
			if !errors.As(e, &fe) || !errors.Is(e, onearchive.ErrFormat) || errors.Is(e, io.ErrUnexpectedEOF) {
				t.Errorf("%s: %v", name, e)
			}
		}
	}
}

func TestTrailingData(t *testing.T) {
	in := append(bytes.Clone(hello), "tail"...)
	z := flate.NewReader(bytes.NewReader(in), flate.WithTrailingData())
	if _, err := io.ReadAll(z); err != nil {
		t.Fatal(err)
	}
	if z.InputOffset() != int64(len(hello)) || string(z.Buffered()) != "tail" {
		t.Error(z.InputOffset(), string(z.Buffered()))
	}
}

func ExampleDecompress() {
	out, err := flate.Decompress([]byte("> "), hello)
	fmt.Printf("%q %v\n", out, err)
	// Output: "> hello hello hello\n" <nil>
}

func ExampleWithDictionary() {
	// A match that reaches back into the dictionary: "hello" from "say hello".
	in := []byte{0x03, 0x13, 0x00}
	out, err := flate.Decompress(nil, in, flate.WithDictionary([]byte("say hello")))
	fmt.Println(string(out), err)
	// Output: hello <nil>
}

// A long-lived compressed connection, flushed message by message, outgrows the
// default limit of 1 GiB of output in time: lift it where the peer is trusted
// to send as much as it likes.
func ExampleWithLimits() {
	var wire bytes.Buffer
	w, err := flate.NewWriter(&wire, flate.DefaultLevel)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(w, "ping"); err != nil {
		log.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		log.Fatal(err)
	}
	z := flate.NewReader(&wire, flate.WithLimits(flate.Limits{
		MaxTotalSize: flate.Unlimited,
	}))
	msg := make([]byte, 4)
	_, err = io.ReadFull(z, msg)
	fmt.Println(string(msg), err)
	// Output: ping <nil>
}

func ExampleWithTrailingData() {
	src := bytes.NewReader(append(bytes.Clone(hello), "next record"...))
	z := flate.NewReader(src, flate.WithTrailingData())
	out, _ := io.ReadAll(z)
	rest, _ := io.ReadAll(io.MultiReader(bytes.NewReader(z.Buffered()), src))
	fmt.Printf("%q then %q\n", out, rest)
	// Output: "hello hello hello\n" then "next record"
}
