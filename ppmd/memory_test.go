package ppmd

import (
	"bytes"
	"io"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
)

// allZero reports the first byte of b that is not zero, or -1.
func allZero(b []byte) int {
	for i, c := range b {
		if c != 0 {
			return i
		}
	}
	return -1
}

// Only what a model is known to have written is cleared, so a write that goes
// unrecorded would leak into the next stream. Small memories fill many times
// over, which runs every path of the allocators.
func TestModelMemoryIsCleared(t *testing.T) {
	noise := make([]byte, 100_000)
	rand.NewChaCha8([32]byte{1}).Read(noise)
	mixed := append(append(sample(300_000, 3), noise...), sample(300_000, 4)...)
	for _, p := range testParams {
		p, err := p.resolve()
		if err != nil {
			t.Fatal(err)
		}
		for i, in := range [][]byte{[]byte("hello, hello, hello"), sample(5_000, 2), mixed, noise} {
			var e encoding
			e.start(p, nil)
			e.write(in)
			e.finish(true)
			packed := *e.out()
			used := e.memory()
			e.release()
			if at := allZero(used.b); at >= 0 {
				t.Fatalf("%+v input %d: byte %d of %d left by the encoder", p, i, at, len(used.b))
			}

			z := decoding{in: source{buf: packed, end: len(packed)}}
			if err := z.start(p); err != nil {
				t.Fatal(err)
			}
			out := make([]byte, len(in))
			for n := 0; n < len(out); {
				var k, status int
				if z.i != nil {
					k, status = z.i.decodeInto(out[n:])
				} else {
					k, status = z.h.decodeInto(out[n:])
				}
				if status != 0 {
					t.Fatalf("%+v input %d: status %d", p, i, status)
				}
				n += k
			}
			used = z.memory()
			z.release()
			if at := allZero(used.b); at >= 0 {
				t.Fatalf("%+v input %d: byte %d of %d left by the decoder", p, i, at, len(used.b))
			}
			if !bytes.Equal(out, in) {
				t.Fatalf("%+v input %d: wrong content", p, i)
			}
		}
	}
}

func (e *encoding) memory() *arena {
	if e.i != nil {
		return e.i.a
	}
	return e.h.a
}

func (z *decoding) memory() *arena {
	if z.i != nil {
		return z.i.a
	}
	return z.h.a
}

// What is cleared after a stream is in step with the stream, not the model.
func TestShortStreamTouchesLittle(t *testing.T) {
	for _, v := range []Variant{VariantH, VariantI} {
		var e encoding
		p, err := Params{Variant: v, Order: 16, Memory: 64 << 20}.resolve()
		if err != nil {
			t.Fatal(err)
		}
		e.start(p, nil)
		e.write([]byte("hello, hello, hello"))
		e.finish(true)
		var r region
		var lo, hi uint32
		if v == VariantI {
			r, lo, hi = e.i.region, e.i.loUnit, e.i.hiUnit
		} else {
			r, lo, hi = e.h.region, e.h.loUnit, e.h.hiUnit
		}
		r.note(lo, hi)
		if n := r.textHi + (r.loHi - r.unitsLo) + (uint32(len(r.a.b)) - r.hiLo); n > 64<<10 {
			t.Errorf("variant %v: %d bytes to clear after 19 of content", v, n)
		}
		e.release()
	}
}

// Streams read one after another share one model's memory, whether the reader
// reached the end or was closed before it.
func TestStreamsShareModelMemory(t *testing.T) {
	const memory, streams = 64 << 20, 40
	content := []byte("hello, hello, hello")
	for _, v := range []Variant{VariantH, VariantI} {
		p := Params{Variant: v, Order: 16, Memory: memory}
		packed, err := Compress(nil, content, p)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for i := range streams {
			z, err := NewReader(bytes.NewReader(packed), p, int64(len(content)))
			if err != nil {
				t.Fatal(err)
			}
			if i%2 == 0 {
				if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, content) {
					t.Fatalf("read %q, %v", got, err)
				}
				continue // not closed: the end gives the memory back
			}
			if _, err := io.ReadFull(z, make([]byte, 3)); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
		}
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; n > 3*memory {
			t.Errorf("variant %v: %d streams allocated %d MiB", v, streams, n>>20)
		}
	}
}

// Model memory is shared by every stream in the program.
func TestConcurrentStreams(t *testing.T) {
	in := sample(20_000, 11)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := Params{Variant: Variant(i % 2), Order: 8, Memory: uint32(1+i%3) << 20}
			for range 10 {
				packed, err := Compress(nil, in, p, WithEndMarker(true))
				if err != nil {
					t.Error(err)
					return
				}
				if out, err := Decompress(nil, packed, p, -1); err != nil || !bytes.Equal(out, in) {
					t.Errorf("%+v: %d bytes, %v", p, len(out), err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Streams that each claim a little more than the one before must not each get a
// block of their own.
func TestGrowingClaimsShareModelMemory(t *testing.T) {
	content := []byte("hello, hello, hello")
	packed, err := Compress(nil, content, Params{Order: 16, Memory: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := range 96 {
		// The model never fills, so its size does not show in the data.
		if got, err := Decompress(nil, packed, Params{Order: 16, Memory: uint32(i+1) << 20}, int64(len(content))); err != nil || !bytes.Equal(got, content) {
			t.Fatalf("%d MiB: %q, %v", i+1, got, err)
		}
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 800<<20 {
		t.Errorf("claims up to 96 MiB allocated %d MiB", n>>20)
	}
}
