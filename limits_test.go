package onearchive_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/xz"
)

// A compressed file may not ask for a dictionary over 8 MiB unless allowed.
func TestDefaultWindow(t *testing.T) {
	var b bytes.Buffer
	w, err := xz.NewWriter(&b, 9)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 20<<20)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = onearchive.OpenBytes(b.Bytes())
	var limit *onearchive.LimitError
	if !errors.As(err, &limit) || limit.Limit != "MaxWindowSize" || limit.Max != onearchive.DefaultMaxWindowSize {
		t.Fatal(err)
	}
	a, err := onearchive.OpenBytes(b.Bytes(), onearchive.WithLimits(onearchive.Limits{MaxWindowSize: 64 << 20}))
	if err != nil {
		t.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, r); n != 20<<20 || err != nil {
			t.Fatal(n, err)
		}
	}
}
