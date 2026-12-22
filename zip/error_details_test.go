package zip_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// A format error says where and what was expected.
func TestFormatErrorDetails(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := w.Add(&zip.Header{Name: "a", Method: zip.Deflate}, bytes.Repeat([]byte("abc"), 100)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		var bad *zip.FormatError
		if !errors.As(err, &bad) || bad.Offset < 0 || bad.Expected == "" {
			t.Errorf("%#v", bad)
		}
	}
	_, err := zip.OpenBytes(b.Bytes()[:22])
	check(err)
	// A damaged entry: a reserved block type.
	damaged := bytes.Clone(b.Bytes())
	damaged[31] = 0x07
	r, err := zip.OpenBytes(damaged)
	if err != nil {
		t.Fatal(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		rc, err := e.Open()
		if err == nil {
			_, err = io.ReadAll(rc)
		}
		check(err)
	}
}
