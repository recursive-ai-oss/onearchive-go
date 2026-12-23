package deflate

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// Matches of every short distance, and of long ones, end everywhere in the
// output: at its very end, and inside the room the inner loop keeps.
func TestMatchCopies(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var plain []byte
	for period := 1; period <= 40; period++ {
		for _, n := range []int{3, 8, 9, 16, 17, 33, 100, 258, 700} {
			seed := make([]byte, period)
			for i := range seed {
				seed[i] = byte(r.Uint32())
			}
			for i := range period + n {
				plain = append(plain, seed[i%period])
			}
		}
	}
	for _, level := range []int{1, 6, 9} {
		for _, cut := range []int{len(plain), len(plain) - 1, len(plain) - 137, len(plain) - 275, 5000, 300, 40} {
			want := plain[:cut]
			in, err := Compress(Raw, nil, want, level, EncodeOptions{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Decompress(Raw, make([]byte, 0, cut), in, DecodeOptions{})
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("level %d, %d bytes, one-shot: %v", level, cut, err)
			}
			for _, read := range []int{1, 300, 1 << 16} {
				got, err := stream(Raw, bytes.NewReader(in), DecodeOptions{}, read)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("level %d, %d bytes, reads of %d: %v", level, cut, read, err)
				}
			}
		}
	}
}
