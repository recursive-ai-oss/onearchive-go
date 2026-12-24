package ppmd

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// decodeOver decodes at most most bytes of packed with a model whose memory was
// filled by junk before the stream started, and says how it ended. It also
// checks that the model leaves its memory cleared.
func decodeOver(t testing.TB, p Params, packed []byte, most int, junk func(block)) ([]byte, string) {
	t.Helper()
	z := decoding{in: source{buf: packed, end: len(packed)}}
	var a *arena
	started := true
	if p.Variant == VariantI {
		z.i = &decoderI{}
		z.i.attach(p.Memory)
		a = z.i.a
		if junk != nil {
			junk(z.i.m)
		}
		z.i.init(p.Order, p.Restore)
		z.i.rc = rangeDecI{in: &z.in}
		z.i.rc.start()
	} else {
		z.h = &decoderH{}
		z.h.attach(p.Memory)
		a = z.h.a
		if junk != nil {
			junk(z.h.m)
		}
		z.h.init(p.Order)
		z.h.rc = rangeDecH{in: &z.in}
		started = z.h.rc.start()
	}
	var out []byte
	status, buf := 0, make([]byte, 4096)
	for started && !z.in.overrun && status == 0 && len(out) < most {
		var n int
		if z.i != nil {
			n, status = z.i.decodeInto(buf[:min(len(buf), most-len(out))])
		} else {
			n, status = z.h.decodeInto(buf[:min(len(buf), most-len(out))])
		}
		out = append(out, buf[:n]...)
	}
	end := fmt.Sprintf("started %v, status %d, short %v, %d bytes of input", started, status, z.in.overrun, z.in.offset())
	if junk != nil {
		// What was not written still holds the junk, which the model
		// cannot know to clear.
		if z.i != nil {
			clear(z.i.m)
		} else {
			clear(z.h.m)
		}
	}
	z.release()
	if at := allZero(a.b); at >= 0 {
		t.Fatalf("%+v: byte %d of %d left in model memory (%s)", p, at, len(a.b), end)
	}
	return out, end
}

// junks are what memory might hold: all ones, which is the allocator's stamp
// of a free block, small numbers, and noise.
func junks(seed byte) []func(block) {
	fill := func(c byte) func(block) {
		return func(m block) {
			for i := range m {
				m[i] = c
			}
		}
	}
	return []func(block){fill(0xff), fill(1), func(m block) { rand.NewChaCha8([32]byte{seed}).Read(m) }}
}

// sameOverJunk requires packed to decode alike whatever model memory held
// before, so that nothing left in it can reach the content.
func sameOverJunk(t testing.TB, p Params, packed []byte, most int, fills []func(block)) {
	t.Helper()
	want, wantEnd := decodeOver(t, p, packed, most, nil)
	for i, junk := range fills {
		got, end := decodeOver(t, p, packed, most, junk)
		if end != wantEnd || !bytes.Equal(got, want) {
			t.Fatalf("%+v over junk %d: %d bytes, %s; over zeros %d bytes, %s\ninput %x", p, i, len(got), end, len(want), wantEnd, packed)
		}
	}
}

// Valid streams that restart or restore their model, cut and changed.
func TestLeftoverMemoryIsNeverRead(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	in := sample(30_000, 9)
	fills := junks(3)
	for _, p := range testParams {
		p, err := p.resolve()
		if err != nil {
			t.Fatal(err)
		}
		if p.Memory > 1<<20 {
			p.Memory = 1 << 20
		}
		packed, err := Compress(nil, in, p, WithEndMarker(true))
		if err != nil {
			t.Fatal(err)
		}
		sameOverJunk(t, p, packed, len(in)+100, fills)
		for i := range 150 {
			bad := bytes.Clone(packed)
			switch i % 4 {
			case 0:
				bad = bad[:r.IntN(len(bad))]
			case 1:
				bad[r.IntN(len(bad))] ^= byte(1 + r.IntN(255))
			case 2: // early, so that the model goes wrong while it is small
				bad[r.IntN(min(64, len(bad)))] ^= byte(1 + r.IntN(255))
			case 3:
				for range 20 {
					bad[r.IntN(len(bad))] = byte(r.IntN(256))
				}
			}
			sameOverJunk(t, p, bad, len(in)+2000, fills[i%3:i%3+1])
		}
	}
}
