package bzip2core_test

import (
	"bytes"
	"testing"

	"recursiveai.org/go/onearchive/bzip2/bzip2core"
)

// encodeRuns applies the first stage and returns its blocks, joined.
func encodeRuns(t *testing.T, data []byte, chunk int) (joined []byte, blocks int) {
	e, err := bzip2core.NewRunEncoder(1)
	if err != nil {
		t.Fatal(err)
	}
	take := func() {
		block, crc := e.Block()
		var d bzip2core.RunDecoder
		plain := make([]byte, 300*len(block)+1)
		n, read := d.Decode(plain, block)
		if read != len(block) || d.AwaitingCount() || bzip2core.UpdateCRC(0, plain[:n]) != crc || len(block) > 100000-19 {
			t.Fatal("bad block", len(block))
		}
		joined = append(joined, block...)
		blocks++
		e.Next()
	}
	for len(data) > 0 {
		n, full := e.Write(data[:min(chunk, len(data))])
		data = data[n:]
		if full {
			take()
		}
	}
	for e.Flush() {
		take()
	}
	if block, _ := e.Block(); len(block) > 0 {
		take()
	}
	return joined, blocks
}

// The blocks do not depend on the writes, whatever run is at their edge.
func TestRunsAtBlockEnd(t *testing.T) {
	filler := make([]byte, 100000)
	for i := range filler {
		filler[i] = byte(i % 251)
	}
	for before := 100000 - 19 - 7; before <= 100000-19; before++ {
		for _, run := range []int{1, 3, 4, 255, 256, 600} {
			data := append(append(bytes.Clone(filler[:before]), bytes.Repeat([]byte{255}, run)...), 'z')
			whole, n := encodeRuns(t, data, len(data))
			pieces, m := encodeRuns(t, data, 3)
			if !bytes.Equal(whole, pieces) || n != m {
				t.Fatal(before, run, n, m)
			}
		}
	}
}

func TestRefused(t *testing.T) {
	var w bzip2core.BlockWriter
	if w.WriteBlock(nil, 0, 0) == nil || w.WriteBlock([]byte("ab"), 2, 0) == nil || w.WriteBits(0, 33) == nil || w.BitLen() != 0 {
		t.Error("writer")
	}
	var c bzip2core.TableChooser
	if c.Choose(nil, 3, 17) == nil || c.Choose([]uint16{3}, 3, 17) == nil || c.Choose([]uint16{2}, 3, 8) == nil {
		t.Error("chooser")
	}
	var m bzip2core.MoveToFront
	if _, err := m.Decode(0); err == nil {
		t.Error("empty list")
	}
	if _, err := new(bzip2core.BlockSorter).Sort(nil, nil); err == nil {
		t.Error("empty block")
	}
}

// FuzzParts gives the parts that read data whatever they can be given.
func FuzzParts(f *testing.F) {
	f.Add([]byte{1, 2, 2}, 0)
	f.Add([]byte("aaaa\xffaaaa\x00nnbaaa"), 3)
	f.Add([]byte{1, 1, 1, 20, 21, 0}, -1)
	f.Fuzz(func(t *testing.T, data []byte, n int) {
		var table bzip2core.Table
		err := table.Build(data[:min(len(data), 300)])
		var next uint32
		for _, b := range data {
			next = next<<8 | uint32(b)
			if s, l := table.Lookup(next); l > 0 && (err != nil || s >= len(data) || int(data[s]) != l) {
				t.Fatal("symbol", s, l)
			}
		}
		block := make([]byte, len(data))
		_ = bzip2core.Inverse(block, data, n)

		var whole, pieces bzip2core.RunDecoder
		out := make([]byte, 256*len(data))
		wn, _ := whole.Decode(out, data)
		var got []byte
		small := make([]byte, 1+uint(n)%7)
		for src := data; ; {
			nd, ns := pieces.Decode(small, src[:min(3, len(src))])
			got, src = append(got, small[:nd]...), src[ns:]
			if len(src) == 0 && nd < len(small) {
				break
			}
		}
		if !bytes.Equal(got, out[:wn]) {
			t.Fatal("run decoding depends on the pieces")
		}
	})
}

// The schedule repeats every 512 flips, and the first flip is two bytes short of
// its first distance.
func TestFirstFlip(t *testing.T) {
	if got := bzip2core.FlipGap(511) - 2; got != bzip2core.FirstFlip {
		t.Errorf("FirstFlip = %d, the schedule says %d", bzip2core.FirstFlip, got)
	}
}
