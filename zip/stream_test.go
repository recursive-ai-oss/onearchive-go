package zip_test

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/zip"
)

func TestStreamReader(t *testing.T) {
	data := build("", sample...)
	for _, read := range []bool{true, false} {
		s := zip.NewStreamReader(iotest.OneByteReader(bytes.NewReader(data)))
		for i, want := range sample {
			h, err := s.Next()
			if err != nil {
				t.Fatal(read, i, err)
			}
			if h.Name != want.name {
				t.Fatalf("entry %d is %q", i, h.Name)
			}
			if !read {
				continue
			}
			got, err := io.ReadAll(s)
			if err != nil || !bytes.Equal(got, want.data) {
				t.Fatal(want.name, len(got), err)
			}
			if h.Size != int64(len(want.data)) {
				t.Error(want.name, "size", h.Size)
			}
		}
		for range 2 {
			if _, err := s.Next(); err != io.EOF {
				t.Fatal(err)
			}
		}
	}
}

func TestStreamReaderErrors(t *testing.T) {
	// An undecodable entry of known size is reported and passed over.
	b := build("", testEntry{name: "z", data: pattern(9000), method: 93}, testEntry{name: "a", data: []byte("ok")})
	s := zip.NewStreamReader(bytes.NewReader(b))
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, zip.ErrUnsupported) {
		t.Fatal(err)
	}
	if h, err := s.Next(); err != nil || h.Name != "a" {
		t.Fatal(err)
	}

	// Limits: entries, declared total, and output whose size is not declared.
	for _, c := range []struct {
		limits     zip.Limits
		descriptor bool
	}{
		{zip.Limits{MaxEntries: 1}, false},
		{zip.Limits{MaxTotalSize: 150}, false},
		{zip.Limits{MaxTotalSize: 150}, true},
		{zip.Limits{MaxEntrySize: 99}, true},
		{zip.Limits{MaxNameLength: 1}, false},
	} {
		e := testEntry{name: "aa", data: pattern(100), method: 8, descriptor: c.descriptor}
		s := zip.NewStreamReader(bytes.NewReader(build("", e, e)), zip.WithLimits(c.limits))
		var err error
		for err == nil {
			if _, err = s.Next(); err == nil {
				_, err = io.Copy(io.Discard, s)
			}
		}
		if !errors.Is(err, zip.ErrLimit) {
			t.Errorf("%+v descriptor %v: %v", c.limits, c.descriptor, err)
		}
	}

	// Every truncation is an error, never a quiet end.
	b = build("", sample[1], sample[4], sample[5])
	for n := range bytes.Index(b, []byte("PK\x01\x02")) {
		s := zip.NewStreamReader(bytes.NewReader(b[:n]))
		var err error
		for err == nil {
			if _, err = s.Next(); err == nil {
				_, err = io.Copy(io.Discard, s)
			}
		}
		if !errors.Is(err, zip.ErrFormat) {
			t.Fatalf("cut to %d bytes: %v", n, err)
		}
	}
}

// Many small entries with descriptors, larger in all than the read-back window.
func TestStreamReaderManyDescriptors(t *testing.T) {
	var list []testEntry
	for i := range 3000 {
		list = append(list, testEntry{name: "e", data: pattern(i % 500), method: 8, descriptor: true})
	}
	list = append(list, testEntry{name: "big", data: pattern(300000), method: 8, descriptor: true})
	s := zip.NewStreamReader(bytes.NewReader(build("", list...)))
	for i, want := range list {
		if _, err := s.Next(); err != nil {
			t.Fatal(i, err)
		}
		if got, err := io.ReadAll(s); err != nil || !bytes.Equal(got, want.data) {
			t.Fatal(i, len(got), err)
		}
	}
	if _, err := s.Next(); err != io.EOF {
		t.Fatal(err)
	}
}
