package onearchive_test

import (
	"bytes"
	"io"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/tar"
)

// A .gz or .tar.gz padded with zeros, as written to a tape or a block device,
// opens like one that is not.
func TestPaddedGzip(t *testing.T) {
	pad := func(data []byte) []byte {
		var b bytes.Buffer
		z, err := gzip.NewWriter(&b, gzip.DefaultLevel)
		if err != nil {
			t.Fatal(err)
		}
		z.Write(data)
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return append(b.Bytes(), make([]byte, 10240)...)
	}
	var tarball bytes.Buffer
	w := tar.NewWriter(&tarball)
	if err := w.Add(&tar.Header{Name: "a.txt", Size: 5}, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string][]byte{".gz": pad([]byte("hello")), ".tar.gz": pad(tarball.Bytes())} {
		for how, open := range map[string]func() (*onearchive.Archive, error){
			"random access": func() (*onearchive.Archive, error) { return onearchive.OpenBytes(in) },
			"stream":        func() (*onearchive.Archive, error) { return onearchive.NewStreamReader(bytes.NewReader(in)) },
		} {
			a, err := open()
			if err != nil {
				t.Fatal(name, how, err)
			}
			entries := 0
			for e, err := range a.Entries() {
				if err != nil {
					t.Fatal(name, how, err)
				}
				entries++
				rc, err := e.Open()
				if err != nil {
					t.Fatal(name, how, err)
				}
				if got, err := io.ReadAll(rc); err != nil || string(got) != "hello" {
					t.Errorf("%s, %s: %q, %v", name, how, got, err)
				}
				rc.Close()
			}
			if entries != 1 {
				t.Errorf("%s, %s: %d entries", name, how, entries)
			}
			a.Close()
		}
	}
}
