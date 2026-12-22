package lz4_test

import (
	"bytes"
	"fmt"
	"testing"

	"recursiveai.org/go/onearchive/lz4"
)

func TestAppendPrefixed(t *testing.T) {
	e, err := lz4.NewBlockEncoder(lz4.DefaultLevel)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range [][]byte{nil, []byte("x"), bytes.Repeat([]byte("prefixed "), 100)} {
		got, err := e.AppendPrefixed([]byte("head"), content)
		want, _ := lz4.CompressPrefixedBlock([]byte("head"), content, lz4.DefaultLevel)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%d bytes: %x, %v; want %x", len(content), got, err, want)
		}
	}
}

func ExampleBlockEncoder_AppendPrefixed() {
	e, err := lz4.NewBlockEncoder(lz4.DefaultLevel)
	if err != nil {
		fmt.Println(err)
		return
	}
	unit, err := e.AppendPrefixed(nil, []byte("hello, hello, hello, hello"))
	if err != nil {
		fmt.Println(err)
		return
	}
	plain, err := lz4.DecompressPrefixedBlock(nil, unit)
	fmt.Printf("%s %v\n", plain, err)
	// Output: hello, hello, hello, hello <nil>
}
