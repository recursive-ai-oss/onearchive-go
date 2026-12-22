package lz4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// legacy builds a legacy frame with one block per content.
func legacy(t *testing.T, blocks ...[]byte) []byte {
	out := binary.LittleEndian.AppendUint32(nil, legacyMagic)
	for _, content := range blocks {
		b, err := CompressBlock(nil, content, DefaultLevel)
		if err != nil {
			t.Fatal(err)
		}
		out = append(binary.LittleEndian.AppendUint32(out, uint32(len(b))), b...)
	}
	return out
}

func TestSingleFrame(t *testing.T) {
	first := bytes.Repeat([]byte("first frame, "), 40000)
	frame := func(content []byte, opts ...WriterOption) []byte {
		b, err := Compress(nil, content, DefaultLevel, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	skip := []byte{0x50, 0x2a, 0x4d, 0x18, 4, 0, 0, 0, 'n', 'o', 't', 'e'}
	trailer := []byte("TRAILER-DATA")
	full := make([]byte, legacyBlockSize)
	for _, c := range []struct {
		name  string
		frame []byte
		want  []byte
	}{
		{"standard", frame(first, WithBlockSize(64<<10), WithBlockChecksum()), first},
		{"after a skippable frame", append(append([]byte{}, skip...), frame(first)...), first},
		{"empty", frame(nil), nil},
		{"legacy", legacy(t, first), first},
	} {
		src := bytes.NewReader(append(append([]byte{}, c.frame...), trailer...))
		z := NewReader(src, WithSingleFrame())
		if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, c.want) {
			t.Fatalf("%s: read %d bytes, %v", c.name, len(got), err)
		}
		if rest, _ := io.ReadAll(src); !bytes.Equal(rest, trailer) || z.InputOffset() != int64(len(c.frame)) {
			t.Fatalf("%s: %q left after %d bytes", c.name, rest, z.InputOffset())
		}
		if got, err := Decompress(nil, append(append([]byte{}, c.frame...), trailer...), WithSingleFrame()); err != nil || !bytes.Equal(got, c.want) {
			t.Fatalf("%s: Decompress: %d bytes, %v", c.name, len(got), err)
		}
	}

	// Frame by frame: a legacy frame that ends in a full block is found to have
	// ended by the magic number behind it, which is not lost.
	want := [][]byte{first, full, []byte("short"), []byte("last")}
	stream := bytes.Join([][]byte{frame(want[0]), legacy(t, want[1]), legacy(t, want[2]), skip, frame(want[3]), skip}, nil)
	z := NewReader(bytes.NewReader(stream), WithSingleFrame())
	if err := z.Next(); err == nil || err == io.EOF {
		t.Fatalf("Next before the first frame: %v", err)
	}
	for i := range want {
		if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, want[i]) {
			t.Fatalf("frame %d: %d bytes, %v", i, len(got), err)
		}
		err := z.Next()
		if (i < 3 && err != nil) || (i == 3 && err != io.EOF) {
			t.Fatalf("Next after frame %d: %v", i, err)
		}
	}
	if z.Next() != io.EOF {
		t.Fatal("Next after the end")
	}

	z.Reset(bytes.NewReader(append(frame(want[3]), trailer...)))
	if _, err := io.ReadAll(z); err != nil {
		t.Fatal(err)
	}
	if err := z.Next(); !errors.Is(err, ErrFormat) {
		t.Fatalf("Next at a trailer: %v", err)
	}
}
