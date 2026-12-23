package flate

import (
	"math/rand"
	"testing"
)

// Data that does not compress, repeated: every level must find the repeats and
// cover them without leaving bytes between one longest match and the next.
func TestRepeatedNoise(t *testing.T) {
	for _, period := range []int{1000, 8000, 30000} {
		noise := make([]byte, period)
		rand.New(rand.NewSource(1)).Read(noise)
		src := make([]byte, 0, 200000+period)
		for len(src) < 200000 {
			src = append(src, noise...)
		}
		for level := 1; level <= 9; level++ {
			c, err := Compress(nil, src, level)
			if err != nil {
				t.Fatal(err)
			}
			// The noise once, and a few bytes for each longest match.
			if limit := period + 5*len(src)/258 + 500; len(c) > limit {
				t.Errorf("period %d, level %d: %d bytes, want at most %d", period, level, len(c), limit)
			}
		}
	}
}
