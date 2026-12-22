package xxhash

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os/exec"
	"testing"
)

func TestStreamingMatchesOneShot(t *testing.T) {
	data := make([]byte, 300)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = byte(r.Uint32())
	}
	for n := 0; n <= len(data); n++ {
		for _, chunk := range []int{1, 7, 16, 33} {
			var a State32
			var b State64
			a.Reset(9)
			b.Reset(9)
			for i := 0; i < n; i += chunk {
				a.Write(data[i:min(n, i+chunk)])
				b.Write(data[i:min(n, i+chunk)])
			}
			if a.Sum32() != Sum32(data[:n], 9) || b.Sum64() != Sum64(data[:n], 9) {
				t.Fatalf("length %d in pieces of %d", n, chunk)
			}
		}
	}
}

// The zstd tool is an independent witness of XXH64: a zstd frame with a
// checksum ends with the low 32 bits of the XXH64 of its content (RFC 8878
// 3.1.1). XXH32 is witnessed by the lz4 tool in the lz4 tests.
func TestXXH64AgainstZstd(t *testing.T) {
	tool, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("no zstd tool")
	}
	for _, n := range []int{0, 1, 3, 4, 15, 16, 31, 32, 63, 1000, 100003} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i*131 + i>>7)
		}
		cmd := exec.Command(tool, "-q", "-c", "--check")
		cmd.Stdin = bytes.NewReader(data)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if want := binary.LittleEndian.Uint32(out[len(out)-4:]); uint32(Sum64(data, 0)) != want {
			t.Errorf("%d bytes: zstd %08x, ours %08x", n, want, uint32(Sum64(data, 0)))
		}
	}
}
