package lz4_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/lz4"
)

// Close reports the error that ended decoding, and no other.
func TestCloseReturnsDecodingError(t *testing.T) {
	var b bytes.Buffer
	w, err := lz4.NewWriter(&b, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	whole := lz4.NewReader(bytes.NewReader(b.Bytes()))
	if _, err := io.ReadAll(whole); err != nil {
		t.Fatal(err)
	}
	early := lz4.NewReader(bytes.NewReader(b.Bytes()))
	if _, err := early.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cut := lz4.NewReader(bytes.NewReader(b.Bytes()[:b.Len()-1]))
	_, readErr := io.ReadAll(cut)
	if err := cut.Close(); readErr == nil || !errors.Is(err, lz4.ErrFormat) || err != readErr {
		t.Error(err, readErr)
	}
	for _, z := range []*lz4.Reader{whole, early, cut} {
		if err := z.Close(); err != nil {
			t.Error(err)
		}
	}
}
