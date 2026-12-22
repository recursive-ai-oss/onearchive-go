package deflate

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/adler32"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"recursiveai.org/go/onearchive/internal/core"
)

func vectors(t testing.TB) (plain []byte, raw map[string][]byte) {
	plain, err := os.ReadFile("testdata/plain.bin")
	if err != nil {
		t.Fatal(err)
	}
	raw = map[string][]byte{}
	names, _ := filepath.Glob("testdata/*.deflate")
	for _, n := range names {
		if raw[n], err = os.ReadFile(n); err != nil {
			t.Fatal(err)
		}
	}
	if len(raw) == 0 {
		t.Fatal("no vectors")
	}
	return plain, raw
}

// wrap puts a raw stream holding plain in the format's wrapper.
func wrap(f Format, raw, plain []byte) []byte {
	switch f {
	case Zlib:
		return binary.BigEndian.AppendUint32(append([]byte{0x78, 0x9c}, raw...), adler32.Checksum(plain))
	case Gzip:
		b := append([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255}, raw...)
		b = binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(plain))
		return binary.LittleEndian.AppendUint32(b, uint32(len(plain)))
	}
	return raw
}

// pieces gives at most n bytes per Read, or a random count for n 0.
type pieces struct {
	data []byte
	n    int
	r    *rand.Rand
}

func (p *pieces) Read(b []byte) (int, error) {
	if len(p.data) == 0 {
		return 0, io.EOF
	}
	n := p.n
	if n == 0 {
		n = 1 + p.r.IntN(5000)
	}
	n = copy(b, p.data[:min(n, len(p.data))])
	p.data = p.data[n:]
	return n, nil
}

func stream(f Format, src io.Reader, opt DecodeOptions, read int) ([]byte, error) {
	var r Reader
	*r.Options() = opt
	r.Reset(f, src)
	var out bytes.Buffer
	p := make([]byte, read)
	for {
		n, err := r.Read(p)
		out.Write(p[:n])
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			return out.Bytes(), err
		}
	}
}

// Every way of cutting up input and output must give the same bytes.
func TestVectors(t *testing.T) {
	plain, raws := vectors(t)
	rng := rand.New(rand.NewPCG(1, 2))
	for name, raw := range raws {
		want := plain
		switch filepath.Base(name) {
		case "stored.deflate":
			want = plain[:70_000]
		case "huffman.deflate":
			want = plain[:20_000]
		}
		for f := Raw; f <= Gzip; f++ {
			in := wrap(f, raw, want)
			for _, dst := range [][]byte{nil, []byte("head"), make([]byte, 0, len(want)), make([]byte, 0, len(want)/2)} {
				got, err := Decompress(f, dst, in, DecodeOptions{})
				if err != nil || !bytes.Equal(got[len(dst):], want) || !bytes.Equal(got[:len(dst)], dst) {
					t.Fatalf("%s %v one-shot: %v", name, f, err)
				}
			}
			for _, n := range []int{1, 7, 16, 100, 4096, 1 << 20, 0, 0, 0} {
				read := 1 + rng.IntN(70_000)
				got, err := stream(f, &pieces{in, n, rng}, DecodeOptions{}, read)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("%s %v in pieces of %d, reads of %d: %d bytes, %v", name, f, n, read, len(got), err)
				}
			}
		}
	}
}

// Each prefix is truncated input, however it arrives, and never a result.
func TestTruncated(t *testing.T) {
	plain, raws := vectors(t)
	rng := rand.New(rand.NewPCG(3, 4))
	for name, raw := range raws {
		for f := Raw; f <= Gzip; f++ {
			in := wrap(f, raw, plain)
			for n := 0; n < len(in)-8; n += 1 + rng.IntN(1+n/8) {
				_, err := Decompress(f, nil, in[:n], DecodeOptions{})
				_, err2 := stream(f, &pieces{in[:n], 100, rng}, DecodeOptions{}, 4096)
				for _, e := range []error{err, err2} {
					if !errors.Is(e, io.ErrUnexpectedEOF) || !errors.Is(e, core.ErrFormat) {
						t.Fatalf("%s %v cut at %d: %v", name, f, n, e)
					}
				}
			}
		}
	}
}

// A sync flush point must be readable before the source gives anything more.
type stall struct {
	t    *testing.T
	data []byte
}

func (s *stall) Read(b []byte) (int, error) {
	if len(s.data) == 0 {
		s.t.Fatal("read past the flushed data before delivering it")
	}
	n := copy(b, s.data)
	s.data = s.data[n:]
	return n, nil
}

func TestDeliversBeforeReading(t *testing.T) {
	// A fixed block holding "a", then an empty stored block: a sync flush.
	var r Reader
	r.Reset(Raw, &stall{t, []byte{0x4a, 0x04, 0x00, 0x00, 0x00, 0xff, 0xff}})
	p := make([]byte, 10)
	if n, err := r.Read(p); err != nil || string(p[:n]) != "a" {
		t.Fatalf("%q, %v", p[:n], err)
	}
}

func FuzzDecode(f *testing.F) {
	_, raws := vectors(f)
	for _, raw := range raws {
		for format := Raw; format <= Gzip; format++ {
			f.Add(uint8(format), wrap(format, raw, nil)[:min(len(raw), 600)], uint16(7))
		}
	}
	f.Add(uint8(0), []byte{0x4a, 0x04, 0x00, 0x00, 0x00, 0xff, 0xff, 0x03, 0x00}, uint16(1))
	f.Add(uint8(2), []byte{0x1f, 0x8b, 8, 0x1f, 0, 0, 0, 0, 0, 3, 1, 0, 'x', 'n', 0, 'c', 0, 0, 0}, uint16(3))
	f.Fuzz(func(t *testing.T, format uint8, in []byte, piece uint16) {
		opt := DecodeOptions{Limits: core.Limits{MaxTotalSize: 1 << 20}, Dict: []byte("dictionary")}
		one, err := Decompress(Format(format%3), nil, in, opt)
		streamed, err2 := stream(Format(format%3), &pieces{data: in, n: 1 + int(piece)}, opt, 1+int(piece))
		if (err == nil) != (err2 == nil) {
			t.Fatalf("one-shot: %v, stream: %v", err, err2)
		}
		if err == nil && !bytes.Equal(one, streamed) {
			t.Fatal("one-shot and stream differ")
		}
	})
}
