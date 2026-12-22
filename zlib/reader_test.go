package zlib_test

import (
	"errors"
	"fmt"
	"hash/adler32"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/zlib"
)

// withDictionary is "hello" compressed by zlib against the dictionary
// "say hello".
func withDictionary() []byte {
	return []byte{0x78, 0xf9, 0x11, 0x52, 0x03, 0x82, 0x03, 0x13, 0x00, 0x06, 0x2c, 0x02, 0x15}
}

func TestDictionary(t *testing.T) {
	for _, opts := range [][]zlib.ReaderOption{nil, {zlib.WithDictionary([]byte("other"))}} {
		_, err := zlib.Decompress(nil, withDictionary(), opts...)
		var de *zlib.DictionaryError
		if !errors.As(err, &de) || de.ID != adler32.Checksum([]byte("say hello")) ||
			!errors.Is(err, zlib.ErrDictionary) || !errors.Is(err, onearchive.ErrDictionary) {
			t.Error(err)
		}
	}
}

func TestChecksum(t *testing.T) {
	in := withDictionary()
	in[len(in)-1] ^= 1
	opt := zlib.WithDictionary([]byte("say hello"))
	if _, err := zlib.Decompress(nil, in, opt); !errors.Is(err, zlib.ErrChecksum) {
		t.Error(err)
	}
	if _, err := zlib.Decompress(nil, in, opt, zlib.WithoutChecksum()); err != nil {
		t.Error(err)
	}
}

func ExampleWithDictionary() {
	out, err := zlib.Decompress(nil, withDictionary(), zlib.WithDictionary([]byte("say hello")))
	fmt.Println(string(out), err)
	// Output: hello <nil>
}

// A header error names where the header starts.
func TestHeaderErrorOffset(t *testing.T) {
	_, err := zlib.Decompress(nil, []byte{0x2d, 0xda, 3, 0, 0, 0, 0, 1})
	var bad *zlib.FormatError
	if !errors.As(err, &bad) || bad.Offset != 0 {
		t.Error(err)
	}
}
