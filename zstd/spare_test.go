package zstd

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// Decompress may write past its result, into dst's spare capacity, but never
// content of an earlier call.
func TestSpareCapacityKeepsNothingEarlier(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	earlier := make([]byte, 100_000)
	for i := range earlier {
		earlier[i] = byte('A' + rng.IntN(16))
	}
	first, err := Compress(nil, earlier, 3)
	if err != nil {
		t.Fatal(err)
	}
	// The pool may hand out another decoder; many turns make sure of a reuse.
	for i := range 300 {
		var plain []byte
		for len(plain) < 200+i {
			if len(plain) > 20 && rng.IntN(2) == 0 {
				from := rng.IntN(len(plain) - 10)
				plain = append(plain, plain[from:from+4+rng.IntN(6)]...)
			} else {
				plain = append(plain, byte('a'+rng.IntN(16)))
			}
		}
		packed, err := Compress(nil, plain, 3)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Decompress(nil, first); err != nil {
			t.Fatal(err)
		}
		out, err := Decompress(make([]byte, 0, len(plain)+200), packed)
		if err != nil || !bytes.Equal(out, plain) {
			t.Fatal(err)
		}
		if at := bytes.IndexAny(out[len(out):cap(out)], "ABCDEFGHIJKLMNOP"); at >= 0 {
			t.Fatalf("%d bytes of content: an earlier call's content %d bytes past the end", len(plain), at)
		}
	}
}
