package lz4

import (
	"strings"
	"testing"
)

func TestTrainDictionarySizeOutOfRange(t *testing.T) {
	samples := [][]byte{[]byte(strings.Repeat("a sample record ", 8))}
	for _, size := range []int{-1, 0, 64 << 10, 64<<10 + 1} {
		_, err := TrainDictionary(samples, size, 1)
		if ok := size >= 0 && size <= 64<<10; (err == nil) != ok {
			t.Errorf("size %d: %v", size, err)
		}
	}
}
