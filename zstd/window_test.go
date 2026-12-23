package zstd_test

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/zstd"
)

// A frame of a few bytes that declares a window of 128 MiB (RFC 8878 3.1.1.1.2:
// exponent 17), with no content size.
var wideFrame = []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 17 << 3, 0x29, 0x00, 0x00, 'h', 'e', 'l', 'l', 'o'}

// A decoder's memory grows with the content, not with what the header claims.
func TestDeclaredWindowIsNotAllocated(t *testing.T) {
	for name, decode := range map[string]func() ([]byte, error){
		"Decompress": func() ([]byte, error) { return zstd.Decompress(nil, wideFrame) },
		"Reader": func() ([]byte, error) {
			z := zstd.NewReader(bytes.NewReader(wideFrame))
			defer z.Close()
			return io.ReadAll(z)
		},
		"archive": func() ([]byte, error) {
			a, err := onearchive.OpenBytes(wideFrame)
			if err != nil {
				return nil, err
			}
			defer a.Close()
			for e, err := range a.Entries() {
				if err != nil {
					return nil, err
				}
				r, err := e.Open()
				if err != nil {
					return nil, err
				}
				return io.ReadAll(r)
			}
			return nil, nil
		},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		out, err := decode()
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; err != nil || string(out) != "hello" || n > 8<<20 {
			t.Errorf("%s: %q, %d bytes allocated, %v", name, out, n, err)
		}
	}
}

// Close reports the error that ended decoding, and no other.
func TestCloseReturnsDecodingError(t *testing.T) {
	whole := zstd.NewReader(bytes.NewReader(wideFrame))
	if _, err := io.ReadAll(whole); err != nil {
		t.Fatal(err)
	}
	early := zstd.NewReader(bytes.NewReader(wideFrame))
	if _, err := early.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cut := zstd.NewReader(bytes.NewReader(wideFrame[:len(wideFrame)-1]))
	_, readErr := io.ReadAll(cut)
	if err := cut.Close(); readErr == nil || !errors.Is(err, zstd.ErrFormat) || err != readErr {
		t.Error(err, readErr)
	}
	for _, z := range []*zstd.Reader{whole, early, cut} {
		if err := z.Close(); err != nil {
			t.Error(err)
		}
	}
}

// A match beyond the window is refused also once a Reader has gone round its
// window, when what it would reach is still in the buffer.
func TestMatchBeyondWindow(t *testing.T) {
	src := make([]byte, 450<<10)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range src {
		src[i] = byte(r.Uint32())
	}
	// The end repeats what is 150 KiB behind it.
	src = append(src, src[len(src)-150<<10:len(src)-100<<10]...)
	var b bytes.Buffer
	w, err := zstd.NewWriter(&b, 3, zstd.WithWindowLog(18))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	frame := b.Bytes()
	if len(frame) > len(src)-40<<10 || frame[5] != 8<<3 {
		t.Fatal("the repeat was not found, or the header is not as expected", len(frame), frame[5])
	}
	// Declare a window of 128 KiB instead of 256 KiB.
	frame[5] = 7 << 3
	_, one := zstd.Decompress(nil, frame)
	_, streamed := io.ReadAll(zstd.NewReader(bytes.NewReader(frame)))
	for _, err := range []error{one, streamed} {
		if !errors.Is(err, zstd.ErrFormat) {
			t.Error(err)
		}
	}
}
