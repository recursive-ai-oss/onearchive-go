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
	for _, cfg := range []Config{
		{DictionarySize: 1 << 16, LC: 3, PB: 2, MatchFinder: HC4, NiceLength: 32, Depth: 16},
		{DictionarySize: 1 << 16, LC: 3, PB: 2, MatchFinder: BT4, NiceLength: 32, Depth: 16},
		{DictionarySize: 1 << 16, LC: 3, PB: 2, MatchFinder: HC4, NiceLength: 32, Depth: rowWidth, Fast: true},
	} {
		mf := cfg.MatchFinder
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

// An encoder that has been used writes what a new one does, whatever it was
// used for: the positions its tables still hold are not taken up again.
func TestReusedTables(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var data []byte
	for len(data) < 300_000 {
		if len(data) > 100 && r.IntN(3) == 0 {
			from := r.IntN(len(data) - 90)
			data = append(data, data[from:from+r.IntN(90)]...)
		} else {
			data = append(data, byte('a'+r.IntN(20)))
		}
	}
	rows := Config{DictionarySize: 1 << 18, LC: 3, PB: 2, MatchFinder: HC4, NiceLength: 32, Depth: 4, Fast: true, LazyLength: 5}
	chain, smaller, tree := rows, rows, rows
	chain.Depth = 8
	smaller.DictionarySize = 200_000 // tables of the same size
	tree.MatchFinder = BT4
	encode := func(e *Encoder, cfg Config) []byte {
		if err := e.Reset(cfg); err != nil {
			t.Fatal(err)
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
	e := new(Encoder)
	for i, cfg := range []Config{rows, chain, rows, smaller, rows, tree, smaller, chain} {
		if !bytes.Equal(encode(e, cfg), encode(new(Encoder), cfg)) {
			t.Errorf("stream %d: other output from a used encoder", i)
		}
	}
}
