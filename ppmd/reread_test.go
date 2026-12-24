package ppmd

import (
	"bytes"
	"io"
	"testing"
)

// A Reader closed twice gives its model memory back once, so no two readers
// can have the same block.
func TestCloseTwiceGivesMemoryBackOnce(t *testing.T) {
	p := Params{Variant: VariantH, Order: 6, Memory: 1 << 20}
	data := bytes.Repeat([]byte("onearchive "), 20_000)
	packed, err := Compress(nil, data, p)
	if err != nil {
		t.Fatal(err)
	}
	open := func() *Reader {
		z, err := NewReader(bytes.NewReader(packed), p, int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(z, make([]byte, 100)); err != nil {
			t.Fatal(err)
		}
		return z
	}
	first := open()
	first.Close()
	first.Close()
	a, b := open(), open()
	if a.h.a == b.h.a {
		t.Fatal("two readers share a block")
	}
	for _, z := range []*Reader{a, b} {
		if rest, err := io.ReadAll(z); err != nil || !bytes.Equal(rest, data[100:]) {
			t.Errorf("%d bytes, %v", len(rest), err)
		}
	}
}
