package ppmd

import (
	"bytes"
	"os"
	"testing"
)

// Streams 7-Zip wrote, over content that does not fit the model memory: this
// library must write the same bytes and read them back. testdata/SOURCE.md says
// how they were made.
func TestSevenZipStreams(t *testing.T) {
	for _, c := range []struct {
		name   string
		params Params
		size   int
		seed   uint64
	}{
		{"h-small", Params{Order: 32, Memory: 64 << 10}, 60_000, 11},
		{"i-restart", Params{Variant: VariantI, Order: 16, Memory: 1 << 20}, 450_000, 12},
		{"i-cutoff", Params{Variant: VariantI, Order: 16, Memory: 1 << 20, Restore: CutOff}, 450_000, 12},
	} {
		want, err := os.ReadFile("testdata/" + c.name + ".ppmd")
		if err != nil {
			t.Fatal(err)
		}
		content := sample(c.size, c.seed)
		got, err := Compress(nil, content, c.params)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: compressed to %d bytes, 7-Zip to %d, %v", c.name, len(got), len(want), err)
		}
		out, err := Decompress(nil, want, c.params, int64(c.size))
		if err != nil || !bytes.Equal(out, content) {
			t.Errorf("%s: decompressed %d bytes, %v", c.name, len(out), err)
		}
	}
}
