package xz_test

import (
	"errors"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/xz"
)

func TestBlockSizeWithJobSize(t *testing.T) {
	for _, c := range []struct {
		block, job int
		ok         bool
	}{{0, 0, true}, {0, 4096, true}, {4096, 0, true}, {4096, 4096, false}, {1, 4096, false}} {
		_, err := xz.NewWriter(io.Discard, 6, xz.WithBlockSize(c.block), xz.WithLZMA(lzma.WithJobSize(c.job)))
		if c.ok && err != nil || !c.ok && !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("block %d, job %d: %v", c.block, c.job, err)
		}
	}
}
