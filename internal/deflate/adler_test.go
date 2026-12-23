package deflate

import (
	"bytes"
	"hash/adler32"
	"math/rand/v2"
	"testing"
)

// The sum continues from a value, whatever the lengths of the pieces, and does
// not overflow on the largest bytes.
func TestUpdateAdler(t *testing.T) {
	random := make([]byte, 40000)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range random {
		random[i] = byte(r.Uint32())
	}
	for _, data := range [][]byte{random, bytes.Repeat([]byte{0xff}, len(random))} {
		for _, n := range []int{0, 1, 7, 8, 127, 128, 129, 255, 256, 5503, 5504, 5505, 5552, 11008, 40000} {
			if got, want := updateAdler(1, data[:n]), adler32.Checksum(data[:n]); got != want {
				t.Fatalf("%d bytes: %08x, want %08x", n, got, want)
			}
		}
		sum, at := uint32(1), 0
		for at < len(data) {
			n := min(r.IntN(12000), len(data)-at)
			sum = updateAdler(sum, data[at:at+n])
			at += n
		}
		if want := adler32.Checksum(data); sum != want {
			t.Fatalf("in pieces: %08x, want %08x", sum, want)
		}
	}
	// From the largest sums there are.
	full := bytes.Repeat([]byte{0xff}, 5504*2+100)
	const top = 65520<<16 | 65520
	s1, s2 := uint64(65520), uint64(65520)
	for _, c := range full {
		s1 += uint64(c)
		s2 += s1
	}
	if got, want := updateAdler(top, full), uint32(s2%65521<<16|s1%65521); got != want {
		t.Fatalf("from the top: %08x, want %08x", got, want)
	}
}
