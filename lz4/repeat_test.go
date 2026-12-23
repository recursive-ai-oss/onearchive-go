package lz4

import (
	"math/rand"
	"testing"
)

// Data that does not compress, three times over: every level must find the
// second and third copy, however soon it skips through the first. The period
// stays within the 64 KiB a match can reach back.
func TestRepeatedNoise(t *testing.T) {
	for _, period := range []int{1000, 3000, 8000, 16000, 30000, 45000, 60000} {
		for seed := range 5 {
			noise := make([]byte, period)
			rand.New(rand.NewSource(int64(seed + 1))).Read(noise)
			src := append(append(append([]byte(nil), noise...), noise...), noise...)
			for level := -1; level <= MaxLevel; level++ {
				c, err := Compress(nil, src, level)
				if err != nil {
					t.Fatal(err)
				}
				if limit := period + period/10 + 200; len(c) > limit {
					t.Errorf("period %d, seed %d, level %d: %d bytes, want at most %d", period, seed+1, level, len(c), limit)
				}
			}
		}
	}
}
