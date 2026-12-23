package onearchive_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/lzip"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/xz"
)

// A decoder's memory grows with the content, not with the dictionary that a
// header declares: here tiny files that declare 128
// MiB, the most that is accepted by default.
func TestDeclaredDictionaryIsNotAllocated(t *testing.T) {
	const declared = 128 << 20
	hello := []byte("hello")

	alone, err := lzma.Compress(nil, hello, 6)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(alone[1:], declared) // the .lzma header
	// The same, claiming 512 MiB of content too.
	long := bytes.Clone(alone)
	binary.LittleEndian.PutUint64(long[5:], 512<<20)

	member, err := lzip.Compress(nil, hello, 6)
	if err != nil {
		t.Fatal(err)
	}
	member[5] = 27 // lzip format: the dictionary size is 2 to this power

	stream, err := xz.Compress(nil, hello, 6)
	if err != nil {
		t.Fatal(err)
	}
	// xz-file-format 3.1 and 5.3.1: the block header follows the 12 bytes of
	// the stream header, ends in its CRC-32 and here names one filter, LZMA2,
	// whose property 30 stands for 128 MiB.
	block := stream[12 : 12+4*(int(stream[12])+1)]
	i := bytes.Index(block, []byte{0x21, 0x01})
	if i < 0 {
		t.Fatal("no LZMA2 filter")
	}
	block[i+2] = 30
	binary.LittleEndian.PutUint32(block[len(block)-4:], crc32.ChecksumIEEE(block[:len(block)-4]))

	type decoder struct {
		whole  func([]byte) ([]byte, error)
		reader func(io.Reader) io.Reader
		name   string // tells the root package the format
	}
	alones := decoder{
		func(b []byte) ([]byte, error) { return lzma.Decompress(nil, b) },
		func(r io.Reader) io.Reader { return lzma.NewReader(r) },
		"f.lzma",
	}
	for _, c := range []struct {
		name  string
		in    []byte
		cut   bool // the content ends before what is declared
		codec decoder
	}{
		{"lzma", alone, false, alones},
		{"lzma declaring its size", long, true, alones},
		{"lzip", member, false, decoder{
			func(b []byte) ([]byte, error) { return lzip.Decompress(nil, b) },
			func(r io.Reader) io.Reader { return lzip.NewReader(r) },
			"f.lz",
		}},
		{"xz", stream, false, decoder{
			func(b []byte) ([]byte, error) { return xz.Decompress(nil, b) },
			func(r io.Reader) io.Reader { return xz.NewReader(r) },
			"f.xz",
		}},
	} {
		// The header does say 128 MiB: a lower limit refuses it.
		_, err := onearchive.OpenBytes(c.in, onearchive.WithFileName(c.codec.name),
			onearchive.WithLimits(onearchive.Limits{MaxWindowSize: declared - 1}))
		var limit *onearchive.LimitError
		if !errors.As(err, &limit) || limit.Limit != "MaxWindowSize" || limit.Value != declared {
			t.Errorf("%s: %v", c.name, err)
		}
		for how, decode := range map[string]func() ([]byte, error){
			"Decompress": func() ([]byte, error) { return c.codec.whole(c.in) },
			"Reader":     func() ([]byte, error) { return io.ReadAll(c.codec.reader(bytes.NewReader(c.in))) },
			"archive": func() ([]byte, error) {
				a, err := onearchive.OpenBytes(c.in, onearchive.WithFileName(c.codec.name))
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
			if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
				t.Errorf("%s, %s: %d bytes allocated", c.name, how, n)
			}
			// The cut ones end in an error.
			if c.cut != (err != nil) || !c.cut && string(out) != "hello" {
				t.Errorf("%s, %s: %q, %v", c.name, how, out, err)
			}
		}
	}
}
