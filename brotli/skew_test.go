package brotli

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// Counts in Fibonacci proportion give the deepest Huffman code there is, past
// the 15 bits the format allows, so every quality has to limit its lengths.
func TestRoundTripSteepCounts(t *testing.T) {
	var src []byte
	for s, a, b := 0, 1, 1; s < 24; s, a, b = s+1, b, a+b {
		src = append(src, bytes.Repeat([]byte{byte(s)}, a)...)
	}
	r := rand.New(rand.NewPCG(1, 2))
	r.Shuffle(len(src), func(i, j int) { src[i], src[j] = src[j], src[i] })
	for q := MinQuality; q <= MaxQuality; q++ {
		out, err := Compress(nil, src, q)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decompress(nil, out); err != nil || !bytes.Equal(got, src) {
			t.Fatalf("quality %d: %v", q, err)
		}
	}
}
