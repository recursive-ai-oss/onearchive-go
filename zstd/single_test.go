package zstd

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestSingleFrame(t *testing.T) {
	first := bytes.Repeat([]byte("first frame, "), 40000) // several blocks
	frame := func(content []byte, opts ...WriterOption) []byte {
		b, err := Compress(nil, content, DefaultLevel, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	skip := []byte{0x50, 0x2a, 0x4d, 0x18, 4, 0, 0, 0, 'n', 'o', 't', 'e'}
	a := append(append([]byte{}, skip...), frame(first, WithChecksum())...)
	empty := frame(nil)
	last := frame([]byte("last"))
	trailer := []byte("TRAILER-DATA")
	frames := bytes.Join([][]byte{a, skip, empty, last}, nil)

	// What follows a frame is still in the source.
	src := bytes.NewReader(append(append([]byte{}, a...), trailer...))
	z := NewReader(src, WithSingleFrame())
	if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, first) {
		t.Fatalf("read %d bytes, %v", len(got), err)
	}
	if rest, _ := io.ReadAll(src); !bytes.Equal(rest, trailer) || z.InputOffset() != int64(len(a)) {
		t.Fatalf("%q left after %d bytes", rest, z.InputOffset())
	}

	// Frame by frame, over skippable frames, then the end.
	notes := 0
	z = NewReader(bytes.NewReader(append(append([]byte{}, frames...), skip...)), WithSingleFrame(),
		WithSkippableHandler(func(int, []byte) error { notes++; return nil }))
	if err := z.Next(); err == nil || err == io.EOF {
		t.Fatalf("Next before the first frame: %v", err)
	}
	for i, want := range [][]byte{first, nil, []byte("last")} {
		var got bytes.Buffer
		if _, err := z.WriteTo(&got); err != nil || !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("frame %d: %d bytes, %v", i, got.Len(), err)
		}
		err := z.Next()
		if (i < 2 && err != nil) || (i == 2 && err != io.EOF) {
			t.Fatalf("Next after frame %d: %v", i, err)
		}
	}
	if n, err := z.Read(make([]byte, 1)); n != 0 || err != io.EOF || z.Next() != io.EOF || notes != 3 {
		t.Fatalf("at the end: %d, %v, %d skippable frames", n, err, notes)
	}

	// Next reports what is not a frame.
	z.Reset(bytes.NewReader(append(append([]byte{}, last...), trailer...)))
	if _, err := io.ReadAll(z); err != nil {
		t.Fatal(err)
	}
	if err := z.Next(); !errors.Is(err, ErrFormat) {
		t.Fatalf("Next at a trailer: %v", err)
	}

	if got, err := Decompress(nil, append(append([]byte{}, a...), trailer...), WithSingleFrame()); err != nil || !bytes.Equal(got, first) {
		t.Fatalf("Decompress: %d bytes, %v", len(got), err)
	}
}
