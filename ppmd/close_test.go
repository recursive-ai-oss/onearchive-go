package ppmd_test

import (
	"bytes"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/ppmd"
)

// Readers share model memory through the package.
func TestCloseDuringRead(t *testing.T) {
	first, second := closetest.Data(1, 200<<10), closetest.Data(2, 200<<10)
	for name, v := range map[string]ppmd.Variant{"H": ppmd.VariantH, "I": ppmd.VariantI} {
		t.Run(name, func(t *testing.T) {
			params := ppmd.Params{Variant: v, Order: 6, Memory: 1 << 22}
			compress := func(data []byte) []byte {
				out, err := ppmd.Compress(nil, data, params)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			open := func(src io.Reader, size int) io.ReadCloser {
				z, err := ppmd.NewReader(src, params, int64(size))
				if err != nil {
					t.Fatal(err)
				}
				return z
			}
			a, b := compress(first), compress(second)
			closetest.Run(t, closetest.Case{
				Open:  func(src *closetest.Source) io.ReadCloser { return open(src, len(first)) },
				Input: a, First: first, Before: 1000,
				Other:  func() io.ReadCloser { return open(bytes.NewReader(b), len(second)) },
				Second: second,
				Closed: fs.ErrClosed,
			})
		})
	}
}

func TestCloseTwiceAfterDamage(t *testing.T) {
	z, err := ppmd.NewReader(bytes.NewReader(nil), ppmd.Params{Variant: ppmd.VariantH, Order: 6, Memory: 1 << 20}, 10)
	if err != nil {
		t.Fatal(err)
	}
	_, failed := z.Read(make([]byte, 1))
	if failed == nil {
		t.Fatal("empty input was read")
	}
	for range 2 {
		if err := z.Close(); err != failed {
			t.Errorf("Close: %v, want %v", err, failed)
		}
	}
}
