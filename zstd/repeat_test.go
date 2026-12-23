package zstd

import (
	"math/rand"
	"testing"
)

// Data that does not compress, three times over: every level must find the
// second and third copy, however soon it skips through the first.
func TestRepeatedNoise(t *testing.T) {
	for _, period := range []int{1000, 3000, 8000, 30000, 100000, 300000} {
		noise := make([]byte, period)
		rand.New(rand.NewSource(1)).Read(noise)
		src := append(append(append([]byte(nil), noise...), noise...), noise...)
		for level := 1; level <= 12; level++ {
			c, err := Compress(nil, src, level)
			if err != nil {
				t.Fatal(err)
			}
			if limit := period + period/10 + 2000; len(c) > limit {
				t.Errorf("period %d, level %d: %d bytes, want at most %d", period, level, len(c), limit)
			}
		}
	}
}
