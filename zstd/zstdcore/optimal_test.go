package zstdcore

import "testing"

// The optimal parsers can reach the end of a block of MaxBlockSize without a
// sequence, and then price a literals length of the whole block.
func TestPriceOfABlockOfLiterals(t *testing.T) {
	var o optimal
	o.begin(make([]byte, MaxBlockSize))
	if got, want := o.litLengthPrice(MaxBlockSize), o.litLengthPrice(MaxBlockSize-1); got != want {
		t.Errorf("price %d, want %d", got, want)
	}
}
