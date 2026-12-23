package deflate

import (
	"bytes"
	"hash/adler32"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"
)

func inputs(t testing.TB) map[string][]byte {
	plain, _ := vectors(t)
	rng := rand.New(rand.NewPCG(5, 6))
	random := make([]byte, 200_000)
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	skewed := make([]byte, 100_000)
	for i := range skewed {
		skewed[i] = byte(rng.ExpFloat64() * 3)
	}
	// Crosses several segments, with matches at every distance up to the window.
	long := bytes.Repeat(plain, 4)
	long = append(long, random[:40_000]...)
	long = append(long, long[len(long)-32768:]...)
	return map[string][]byte{
		"empty": {}, "one": []byte("a"), "three": []byte("aaa"), "tiny": []byte("hello hello hello"),
		"zeros": make([]byte, 300_000), "random": random, "skewed": skewed, "plain": plain, "long": long,
		"segment": long[:segmentSize], "segment+1": long[:segmentSize+1], "large segment+1": long[:4*segmentSize+1],
	}
}

func write(t testing.TB, f Format, src []byte, level int, opt EncodeOptions, piece func() int) []byte {
	var out bytes.Buffer
	var z Writer
	if err := z.Init(f, &out, level, opt); err != nil {
		t.Fatal(err)
	}
	for len(src) > 0 {
		n := min(piece(), len(src))
		if _, err := z.Write(src[:n]); err != nil {
			t.Fatal(err)
		}
		src = src[n:]
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func check(t testing.TB, f Format, packed, want []byte, dict []byte) {
	t.Helper()
	got, err := Decompress(f, nil, packed, DecodeOptions{Dict: dict})
	if err != nil || !bytes.Equal(got, want) {
		i := 0
		for i < min(len(got), len(want)) && got[i] == want[i] {
			i++
		}
		t.Fatalf("round trip of %d packed: %d of %d bytes, differing at %d, %v", len(packed), len(got), len(want), i, err)
	}
}

// Every level and strategy must round-trip within the bound, and give the same
// bytes one-shot, streamed in any pieces, and from a used encoder.
func TestRoundTrip(t *testing.T) {
	data := inputs(t)
	rng := rand.New(rand.NewPCG(7, 8))
	dict := data["plain"][1000:41000]
	for level := 0; level <= 12; level++ {
		for name, src := range data {
			for s := DefaultStrategy; s <= FixedCodes; s++ {
				if s != DefaultStrategy && (level != 6 && level != 1 && level != 11 || name == "long") {
					continue
				}
				for _, d := range [][]byte{nil, dict} {
					if d != nil && name != "plain" && name != "tiny" && name != "long" {
						continue
					}
					opt := EncodeOptions{Strategy: s, Dict: d}
					f := Format(level % 3)
					if f == Gzip && d != nil {
						f = Zlib
					}
					one, err := Compress(f, []byte("head"), src, level, opt, nil)
					if err != nil || string(one[:4]) != "head" {
						t.Fatal(err)
					}
					one = one[4:]
					if len(one) > Bound(f, len(src))+4 {
						t.Errorf("level %d %s: %d bytes is over the bound", level, name, len(one))
					}
					check(t, f, one, src, d)
					for _, piece := range []func() int{
						func() int { return 1 << 30 },
						func() int { return 1 + rng.IntN(70_000) },
					} {
						if got := write(t, f, src, level, opt, piece); !bytes.Equal(got, one) {
							t.Fatalf("level %d strategy %d %s dictionary %t: streamed output differs (%d, %d bytes)", level, s, name, d != nil, len(got), len(one))
						}
					}
				}
			}
		}
	}
}

// What is flushed can be decoded at once; after a full flush, on its own.
func TestFlush(t *testing.T) {
	src := inputs(t)["long"]
	for _, level := range []int{0, 1, 3, 6, 9, 10} {
		for _, full := range []bool{false, true} {
			var out bytes.Buffer
			var z Writer
			if err := z.Init(Raw, &out, level, EncodeOptions{}); err != nil {
				t.Fatal(err)
			}
			done, mark, at := 0, 0, 0
			for _, n := range []int{0, 5, 3, 0, 40_000, 200_000, 1} {
				z.Write(src[done : done+n])
				done += n
				if err := z.Flush(full); err != nil {
					t.Fatal(err)
				}
				var r Reader
				r.Reset(Raw, bytes.NewReader(out.Bytes()))
				got := make([]byte, done)
				if _, err := io.ReadFull(&r, got); err != nil || !bytes.Equal(got, src[:done]) {
					t.Fatalf("level %d full %t after %d bytes: %v", level, full, done, err)
				}
				if n == 200_000 {
					mark, at = out.Len(), done
				}
			}
			z.Write(src[done:])
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			check(t, Raw, out.Bytes(), src, nil)
			if full {
				check(t, Raw, out.Bytes()[mark:], src[at:], nil)
			}
		}
	}
}

// Rebasing the index must not change what is found.
func TestRebase(t *testing.T) {
	src := inputs(t)["long"]
	for _, level := range []int{1, 2, 6, 10} {
		want, _ := Compress(Raw, nil, src, level, EncodeOptions{}, nil)
		var out bytes.Buffer
		var z Writer
		z.Init(Raw, &out, level, EncodeOptions{})
		// Just below where the next slide rebases.
		z.enc.base, z.enc.high = 1<<30-1000, 1<<30-1000
		z.enc.chain.Slide(1<<30 - 1000)
		z.enc.tree.Slide(1<<30 - 1000)
		z.Write(src)
		z.Close()
		if !bytes.Equal(out.Bytes(), want) || z.enc.base > 1<<29 {
			t.Errorf("level %d: output changed, or no rebase (base %d)", level, z.enc.base)
		}
	}
}

// bytesPerRun is the memory run allocates, averaged over many calls.
func bytesPerRun(run func()) uint64 {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const runs = 200
	run()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		run()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / runs
}

// A reused Writer keeps its tables and buffers, far more than this.
func TestReuseKeepsBuffers(t *testing.T) {
	src := inputs(t)["plain"][:20_000]
	for _, level := range []int{0, 1, 6, 9, 11} {
		var z Writer
		z.Init(Gzip, io.Discard, level, EncodeOptions{})
		n := bytesPerRun(func() {
			z.Reset(io.Discard)
			z.Write(src)
			z.Close()
		})
		if n > 4<<10 {
			t.Errorf("level %d: %d bytes allocated per reuse", level, n)
		}
	}
}

func FuzzRoundTrip(f *testing.F) {
	plain, _ := vectors(f)
	f.Add([]byte(""), uint8(6), uint8(0), uint16(1))
	f.Add([]byte("abababababababab"), uint8(12), uint8(0), uint16(3))
	f.Add(plain[:5000], uint8(1), uint8(0), uint16(700))
	f.Add(make([]byte, 9000), uint8(9), uint8(2), uint16(17))
	f.Fuzz(func(t *testing.T, src []byte, level, strategy uint8, piece uint16) {
		opt := EncodeOptions{Strategy: Strategy(strategy % 4)}
		one, err := Compress(Zlib, nil, src, int(level%13), opt, nil)
		if err != nil {
			t.Fatal(err)
		}
		check(t, Zlib, one, src, nil)
		if got := write(t, Zlib, src, int(level%13), opt, func() int { return 1 + int(piece) }); !bytes.Equal(got, one) {
			t.Fatal("streamed output differs")
		}
	})
}

func TestSizes(t *testing.T) {
	for name, src := range inputs(t) {
		for level := 0; level <= 12; level++ {
			p, _ := Compress(Raw, nil, src, level, EncodeOptions{}, nil)
			if name == "plain" || name == "long" || name == "skewed" {
				t.Log(name, level, len(p))
			}
		}
	}
}

// updateAdler against hash/adler32, over every length around its blocks and
// the largest sums.
func TestUpdateAdler(t *testing.T) {
	full := bytes.Repeat([]byte{0xff}, 20000)
	mixed := inputs(t)["long"][:20000]
	for _, src := range [][]byte{full, mixed} {
		for _, n := range []int{0, 1, 7, 8, 9, 175, 176, 177, 5455, 5456, 5457, 11000, 20000} {
			for _, cut := range []int{0, 1, n / 3, n} {
				if cut > n {
					continue
				}
				if got, want := updateAdler(updateAdler(1, src[:cut]), src[cut:n]), adler32.Checksum(src[:n]); got != want {
					t.Fatalf("%d bytes cut at %d: %#x, want %#x", n, cut, got, want)
				}
			}
		}
	}
}
