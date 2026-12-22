package lzmacore

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// The match finder's positions are rebased when they near the end of their
// range, which takes gigabytes of data to get to. Starting near it, the output
// must be the same.
func TestRebase(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var data []byte
	for len(data) < 700_000 {
		if len(data) > 100 && r.IntN(2) == 0 {
			from := r.IntN(len(data) - 50)
			data = append(data, data[from:from+r.IntN(50)]...)
		} else {
			data = append(data, byte('a'+r.IntN(8)))
		}
	}
	for _, mf := range []MatchFinder{HC4, BT4} {
		cfg := Config{DictionarySize: 1 << 16, LC: 3, PB: 2, MatchFinder: mf, NiceLength: 32, Depth: 16}
		run := func(e *Encoder, off uint32) []byte {
			if err := e.Reset(cfg); err != nil {
				t.Fatal(err)
			}
			if off != 0 {
				e.finder.off = off
			}
			var out []byte
			for rest := data; len(rest) > 0; {
				rest = rest[e.Fill(rest):]
				for more := true; more; {
					out, more = e.EncodeLZMA2(out, len(rest) == 0)
				}
			}
			return out
		}
		want := run(new(Encoder), 0)
		e := new(Encoder)
		// The window moves several times after this.
		if got := run(e, 1<<31-200_000); !bytes.Equal(got, want) {
			t.Errorf("finder %d: other output across a rebase", mf)
		}
		if e.finder.off >= 1<<30 {
			t.Errorf("finder %d: no rebase happened", mf)
		}
		if got := run(e, 0); !bytes.Equal(got, want) {
			t.Errorf("finder %d: other output from a used encoder", mf)
		}
		// A new stream that would pass the end of the range clears instead.
		if got := run(e, 1<<31-1); !bytes.Equal(got, want) {
			t.Errorf("finder %d: other output at the end of the range", mf)
		}
	}
}
