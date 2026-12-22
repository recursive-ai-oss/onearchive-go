package zip_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// fromPipe hides that b can seek.
func fromPipe(b []byte) *zip.StreamReader {
	return zip.NewStreamReader(struct{ io.Reader }{bytes.NewReader(b)})
}

// An archive that arrives as a stream is copied without recompressing.
func ExampleStreamReader_OpenRaw() {
	var source bytes.Buffer
	w := zip.NewWriter(&source)
	if err := w.Add(&zip.Header{Name: "a.txt", Method: zip.Deflate}, bytes.Repeat([]byte("text "), 100)); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	in := zip.NewStreamReader(&source)
	out := zip.NewWriter(io.Discard)
	for {
		h, err := in.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		raw, err := in.OpenRaw()
		if err != nil {
			log.Fatal(err)
		}
		dst, err := out.CreateRaw(h)
		if err != nil {
			log.Fatal(err)
		}
		n, err := io.Copy(dst, raw)
		if err != nil {
			log.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			log.Fatal(err)
		}
		fmt.Println(h.Name, h.Size, "bytes copied as", n < h.Size)
	}
	if err := out.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: a.txt 500 bytes copied as true
}

func TestStreamOpenRaw(t *testing.T) {
	var source bytes.Buffer
	w := zip.NewWriter(&source, zip.WithEncryption(zip.AES256, "secret"))
	headers := []*zip.Header{
		{Name: "deflated", Method: zip.Deflate},
		{Name: "stored", Method: zip.Store},
	}
	for _, h := range headers {
		if err := w.Add(h, pattern(5000)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Without the password, every copy has the bytes of the original.
	in := fromPipe(source.Bytes())
	var copied bytes.Buffer
	out := zip.NewWriter(&copied)
	var old io.Reader
	for {
		h, err := in.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if old != nil {
			if _, err := old.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
				t.Error("reader of the entry before:", err)
			}
		}
		raw, err := in.OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.OpenRaw(); !errors.Is(err, fs.ErrInvalid) {
			t.Error("second OpenRaw:", err)
		}
		if _, err := in.Read(make([]byte, 1)); !errors.Is(err, fs.ErrInvalid) {
			t.Error("Read after OpenRaw:", err)
		}
		dst, err := out.CreateRaw(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(dst, raw); err != nil {
			t.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			t.Fatal(err)
		}
		old = raw
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	want := entries(t, open(t, source.Bytes()))
	got := entries(t, open(t, copied.Bytes(), zip.WithPassword("secret")))
	if len(got) != len(headers) {
		t.Fatal(len(got))
	}
	for i, e := range got {
		if !bytes.Equal(rawBytes(t, e), rawBytes(t, want[i])) {
			t.Error(e.Name, "stored bytes differ")
		}
		if err := checkEntry(e, pattern(5000)); err != nil {
			t.Error(e.Name, err)
		}
	}

	// Part read raw, the rest is passed over; after Read it is too late.
	in = zip.NewStreamReader(bytes.NewReader(source.Bytes()), zip.WithPassword("secret"))
	if _, err := in.OpenRaw(); !errors.Is(err, fs.ErrInvalid) {
		t.Error("before Next:", err)
	}
	if _, err := in.Next(); err != nil {
		t.Fatal(err)
	}
	raw, err := in.OpenRaw()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if h, err := in.Next(); err != nil || h.Name != "stored" {
		t.Fatal(h, err)
	}
	if _, err := in.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := in.OpenRaw(); !errors.Is(err, fs.ErrInvalid) {
		t.Error("after Read:", err)
	}
}

func TestStreamOpenRawRefused(t *testing.T) {
	// Sizes after the data.
	b := build("", testEntry{name: "a", data: pattern(300), method: 8, descriptor: true})
	in := fromPipe(b)
	if _, err := in.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := in.OpenRaw(); !errors.Is(err, zip.ErrUnsupported) {
		t.Error("descriptor:", err)
	}
	if got, err := io.ReadAll(in); err != nil || !bytes.Equal(got, pattern(300)) {
		t.Error("descriptor, then Read:", len(got), err)
	}

	// A method nothing here decodes is copied all the same.
	b = build("", testEntry{name: "a", data: pattern(20), method: 97})
	in = fromPipe(b)
	if _, err := in.Next(); err != nil {
		t.Fatal(err)
	}
	raw, err := in.OpenRaw()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(raw); err != nil || !bytes.Equal(got, pattern(20)) {
		t.Error("unknown method:", got, err)
	}

	// Input that ends early.
	b = build("", testEntry{name: "a", data: pattern(300)})
	in = fromPipe(b[:100])
	if _, err := in.Next(); err != nil {
		t.Fatal(err)
	}
	if raw, err = in.OpenRaw(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(raw); !errors.Is(err, zip.ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("truncated:", err)
	}

	// Limits bound the stored bytes too.
	s := zip.NewStreamReader(bytes.NewReader(build("", testEntry{name: "a", data: pattern(300)})),
		zip.WithLimits(zip.Limits{MaxEntrySize: 100}))
	if _, err := s.Next(); err == nil {
		if _, err = s.OpenRaw(); !errors.Is(err, zip.ErrLimit) {
			t.Error("limit:", err)
		}
	} else if !errors.Is(err, zip.ErrLimit) {
		t.Error(err)
	}
}

func rawBytes(t *testing.T, e *zip.Entry) []byte {
	t.Helper()
	r, err := e.OpenRaw()
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
