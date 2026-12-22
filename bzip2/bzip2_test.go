package bzip2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/bzip2/bzip2core"
)

// naive sorts the rotations of block directly.
func naive(block []byte) ([]byte, int) {
	n := len(block)
	d := append(append([]byte(nil), block...), block...)
	rows := make([]int, n)
	for i := range rows {
		rows[i] = i
	}
	slices.SortStableFunc(rows, func(a, b int) int { return bytes.Compare(d[a:a+n], d[b:b+n]) })
	column := make([]byte, n)
	origin := 0
	for r, i := range rows {
		column[r] = d[i+n-1]
		if i == 0 {
			origin = r
		}
	}
	return column, origin
}

func TestTransform(t *testing.T) {
	var s bzip2core.BlockSorter
	check := func(block []byte) {
		t.Helper()
		want, wantOrigin := naive(block)
		got := make([]byte, len(block))
		origin, err := s.Sort(got, block)
		if err != nil || !bytes.Equal(got, want) || origin != wantOrigin {
			t.Fatalf("block %q: column %q row %d, want %q row %d", block, got, origin, want, wantOrigin)
		}
	}
	// Every string of up to 10 symbols of 2, and up to 6 of 3.
	for _, c := range []struct{ letters, length int }{{2, 10}, {3, 6}} {
		for n := 1; n <= c.length; n++ {
			total := 1
			for range n {
				total *= c.letters
			}
			block := make([]byte, n)
			for v := range total {
				for i, x := 0, v; i < n; i, x = i+1, x/c.letters {
					block[i] = byte('a' + x%c.letters)
				}
				check(block)
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		block := make([]byte, 1+r.IntN(200))
		letters := 1 + r.IntN(4)
		for i := range block {
			block[i] = byte(r.IntN(letters))
		}
		check(block)
		check(bytes.Repeat(block[:1+len(block)/8], 2+r.IntN(5)))
		check(append(bytes.Repeat(block[:1+len(block)/10], 7), 'z'))
	}
}

func inputs() map[string][]byte {
	r := rand.New(rand.NewPCG(3, 4))
	random := make([]byte, 250_000)
	for i := range random {
		random[i] = byte(r.Uint32())
	}
	words := []string{"the", "block", "of", "sorted", "rotations", "and", "a", "row"}
	var text bytes.Buffer
	for text.Len() < 450_000 {
		text.WriteString(words[r.IntN(len(words))])
		text.WriteByte(' ')
	}
	var runs []byte
	for len(runs) < 300_000 {
		runs = append(runs, bytes.Repeat([]byte{byte(r.IntN(3))}, 1+r.IntN(600))...)
	}
	m := map[string][]byte{
		"empty": {}, "one": []byte("x"), "random": random, "text": text.Bytes(), "runs": runs,
		"zeros": make([]byte, 1_000_000), "period": bytes.Repeat([]byte("abcde"), 80_000),
	}
	// Around the block capacity at level 1, with and without a run across it.
	for _, n := range []int{99_980, 99_981, 99_982, 199_962, 199_963} {
		m["capacity-"+strconv.Itoa(n)] = random[:n]
		m["run-at-"+strconv.Itoa(n)] = append(bytes.Clone(random[:n-3]), bytes.Repeat([]byte("z"), 600)...)
	}
	return m
}

func TestRoundTrip(t *testing.T) {
	tool, err := exec.LookPath("bzip2")
	if err != nil {
		t.Log("bzip2 is not installed: checking against ourselves only")
	}
	run := func(in []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tool, args...)
		cmd.Stdin = bytes.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("bzip2 %v: %v", args, err)
		}
		return out
	}
	for name, data := range inputs() {
		for _, level := range []int{1, 9} {
			packed, err := Compress([]byte("x"), data, level)
			if err != nil {
				t.Fatal(err)
			}
			packed = packed[1:]
			plain, err := Decompress([]byte("y"), packed)
			if err != nil || !bytes.Equal(plain[1:], data) {
				t.Fatalf("%s -%d: %d bytes back, %v", name, level, len(plain)-1, err)
			}
			exact, err := Decompress(make([]byte, 0, len(data)), packed)
			if err != nil || !bytes.Equal(exact, data) {
				t.Fatalf("%s -%d into an exact slice: %v", name, level, err)
			}
			if tool == "" {
				continue
			}
			if got := run(packed, "-d", "-c"); !bytes.Equal(got, data) {
				t.Fatalf("%s -%d: the tool decodes %d bytes of %d", name, level, len(got), len(data))
			}
			theirs := run(data, "-c", "-"+strconv.Itoa(level))
			if got, err := Decompress(nil, theirs); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%s -%d from the tool: %d bytes, %v", name, level, len(got), err)
			}
			if len(packed) > len(theirs)+len(theirs)/50+64 {
				t.Errorf("%s -%d: %d bytes, the tool writes %d", name, level, len(packed), len(theirs))
			}
		}
	}
}

func TestMaxCodeLength(t *testing.T) {
	// Fibonacci counts want the deepest tree.
	var data []byte
	for i, a, b := 0, 1, 1; i < 24; i, a, b = i+1, b, a+b {
		data = append(data, bytes.Repeat([]byte{byte(i)}, a)...)
	}
	r := rand.New(rand.NewPCG(5, 6))
	r.Shuffle(len(data), func(i, j int) { data[i], data[j] = data[j], data[i] })
	for n := MinCodeLength; n <= MaxCodeLength; n++ {
		packed, err := Compress(nil, data, 9, WithMaxCodeLength(n))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decompress(nil, packed); err != nil || !bytes.Equal(got, data) {
			t.Fatal(n, err)
		}
	}
	freq := []uint32{1, 1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987}
	lengths := make([]uint8, len(freq))
	if err := new(bzip2core.LengthBuilder).Build(lengths, freq, 9); err != nil || slices.Max(lengths) > 9 {
		t.Fatal(lengths)
	}
}

func TestBadOptions(t *testing.T) {
	for _, level := range []int{-1, 0, 10} {
		if _, err := Compress(nil, nil, level); err == nil {
			t.Error("level", level, "accepted")
		}
	}
	for _, n := range []int{8, 21} {
		if _, err := NewWriter(io.Discard, 9, WithMaxCodeLength(n)); err == nil {
			t.Error("code length", n, "accepted")
		}
	}
}

func TestChunkingAndProcessors(t *testing.T) {
	data := inputs()["runs"]
	want, _ := Compress(nil, data, 1)
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for _, chunk := range []int{1, 7, 255, 4096, 1 << 20} {
		var out bytes.Buffer
		w, _ := NewWriter(&out, 1)
		for rest := data; len(rest) > 0; {
			n := min(chunk, len(rest))
			if m, err := w.Write(rest[:n]); m != n || err != nil {
				t.Fatal(m, err)
			}
			rest = rest[n:]
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatal("chunks of", chunk, "give other bytes")
		}
	}
	for _, r := range []io.Reader{
		iotest.OneByteReader(bytes.NewReader(want)),
		iotest.HalfReader(bytes.NewReader(want)),
		iotest.DataErrReader(bytes.NewReader(want)),
	} {
		if err := iotest.TestReader(NewReader(r), data); err != nil {
			t.Fatal(err)
		}
	}
}

type failing struct{ after int }

var errFull = errors.New("full")

func (f *failing) Write(p []byte) (int, error) {
	if f.after -= len(p); f.after < 0 {
		return 0, errFull
	}
	return len(p), nil
}

type closeCounter struct {
	bytes.Buffer
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestWriterAndCloseRules(t *testing.T) {
	w, _ := NewWriter(&failing{after: 10}, 1)
	data := inputs()["random"]
	if _, err := w.Write(data); !errors.Is(err, errFull) {
		t.Fatal(err)
	}
	if err := w.Close(); !errors.Is(err, errFull) {
		t.Fatal(err)
	}
	var c closeCounter
	w.Reset(&c)
	io.WriteString(w, "abc")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("write after Close")
	}
	r := NewReader(&c)
	if got, err := io.ReadAll(r); string(got) != "abc" || err != nil {
		t.Fatal(string(got), err)
	}
	if err := r.Close(); err != nil || c.closed != 0 {
		t.Fatal(err, c.closed)
	}
	if _, err := r.Read(make([]byte, 1)); err == nil {
		t.Fatal("read after Close")
	}
	var zero Reader
	if _, err := zero.Read(make([]byte, 1)); err == nil {
		t.Fatal("read of the zero Reader")
	}
	two, _ := Compress(nil, []byte("again"), 9)
	zero.Reset(bytes.NewReader(append(two, "rest"...)))
	zero.d.cfg.single = true
	if got, err := io.ReadAll(&zero); string(got) != "again" || err != nil {
		t.Fatal(string(got), err)
	}
	if zero.InputOffset() != int64(len(two)) || string(zero.Buffered()) != "rest" {
		t.Fatal(zero.InputOffset(), string(zero.Buffered()))
	}
}

func TestVectors(t *testing.T) {
	for name, sum := range map[string]string{
		"randomized20k":        "e5ad9b4af78ffba3982284eda49fef048de57e00783dcd9210799a91aa18eeba",
		"text20k-l1":           "a926a65cd944151703f7f2fd117f63251bcf2a3b09a7b9a13e57a513135c4882",
		"text300k-l1":          "f00ddcb94e0a0b22e4098b7f5d41f9459b502f00a4a177c468b821bba9c52567",
		"concat3-empty-middle": "3de01cd322545ba62ba767bac2d6371d1390de6657232383725e7e3c96b8beaa",
	} {
		packed, err := os.ReadFile("testdata/" + name + ".bz2")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := Decompress(nil, packed)
		if got := sha256.Sum256(plain); err != nil || hex.EncodeToString(got[:]) != sum {
			t.Error(name, len(plain), err)
		}
	}
}

func TestConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 20 {
				data := bytes.Repeat([]byte{byte(i), byte(n), 'x'}, 100*n+i)
				packed, err := Compress(nil, data, 1+i)
				got, err2 := Decompress(nil, packed)
				if err != nil || err2 != nil || !bytes.Equal(got, data) {
					t.Error(i, n, err, err2)
				}
			}
		}()
	}
	wg.Wait()
}

func TestDamage(t *testing.T) {
	data := []byte(strings.Repeat("banana bandana ", 40))
	packed, _ := Compress(nil, data, 9)
	for n := range len(packed) {
		_, err := Decompress(nil, packed[:n])
		if !errors.Is(err, ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("cut at", n, err)
		}
		_, err = io.ReadAll(NewReader(bytes.NewReader(packed[:n])))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("cut at", n, "streaming:", err)
		}
	}
	for i := range 8 * len(packed) {
		bad := bytes.Clone(packed)
		bad[i/8] ^= 0x80 >> (i % 8)
		got, err := Decompress([]byte("kept"), bad)
		if err == nil {
			// The level digit and the final padding are not covered by a CRC.
			if !bytes.Equal(got[4:], data) {
				t.Fatal("bit", i, "changes the content unnoticed")
			}
		} else if string(got) != "kept" {
			t.Fatal("bit", i, "returns", len(got), "bytes with an error")
		}
	}
}

func TestLimits(t *testing.T) {
	data := make([]byte, 100_000)
	packed, _ := Compress(nil, data, 9)
	limit := func(l Limits) error {
		_, err := Decompress(nil, packed, WithLimits(l))
		return err
	}
	for name, l := range map[string]Limits{
		"MaxTotalSize":  {MaxTotalSize: int64(len(data) - 1)},
		"MaxWindowSize": {MaxWindowSize: 899_999},
	} {
		var e *LimitError
		if err := limit(l); !errors.As(err, &e) || e.Limit != name {
			t.Error(name, err)
		}
	}
	for _, l := range []Limits{{}, {MaxTotalSize: int64(len(data))}, {MaxTotalSize: Unlimited, MaxWindowSize: 900_000}} {
		if err := limit(l); err != nil {
			t.Error(l, err)
		}
	}
	// A block of one value can expand past a thousandfold: no ratio limit
	// unless asked for.
	big, _ := Compress(nil, make([]byte, 40<<20), 9)
	if _, err := Decompress(nil, big); err != nil {
		t.Fatal(err)
	}
	if _, err := Decompress(nil, big, WithLimits(Limits{MaxExpansionRatio: 100})); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

// oneByteBlock writes a stream of one block holding "a", whose first code length
// is reached in the given number of steps.
func oneByteBlock(steps, selectors int) []byte {
	var w bzip2core.BlockWriter
	put := func(v uint32, n int) { _ = w.WriteBits(v, n) }
	_ = w.WriteHeader(1)
	crc := bzip2core.UpdateCRC(0, []byte("a"))
	put(uint32(bzip2core.BlockMagic>>24), 24)
	put(uint32(bzip2core.BlockMagic&0xffffff), 24)
	put(crc, 32)
	put(0, 25)         // not randomised, original row 0
	put(0x8000>>6, 16) // the row of 0x60
	put(0x8000>>1, 16) // 'a'
	put(2, 3)          // tables
	put(uint32(selectors), 15)
	for range selectors {
		put(0, 1)
	}
	for range 2 {
		put(2, 5) // RUNA, RUNB and the end, 2 bits each
		for i := range steps {
			put(2+uint32(i&1), 2) // up and down
		}
		if steps%2 == 1 {
			put(3, 2)
		}
		put(0, 3)
	}
	put(0b0010, 4) // RUNA, end
	w.WriteEnd(bzip2core.CombineCRC(0, crc))
	return w.Bytes()
}

func TestHeaderBounds(t *testing.T) {
	for _, c := range []struct {
		steps, selectors int
		ok               bool
	}{{0, 1, true}, {40, 1, true}, {42, 1, false}, {0, bzip2core.MaxSelectors + 1, true}, {0, 32767, true}, {0, 0, false}} {
		got, err := Decompress(nil, oneByteBlock(c.steps, c.selectors))
		if c.ok && (err != nil || string(got) != "a") || !c.ok && !errors.Is(err, ErrFormat) {
			t.Error(c, string(got), err)
		}
	}
}

func FuzzDecompress(f *testing.F) {
	for _, s := range []string{"", "a", "aaaaaaaaaaaaaaaaaaaaaaaa", "abracadabra abracadabra", strings.Repeat("\x00", 3000)} {
		packed, _ := Compress(nil, []byte(s), 1)
		f.Add(packed)
		f.Add(append(packed, packed...))
		f.Add(packed[:len(packed)*2/3])
	}
	for _, name := range []string{"randomized20k", "concat3-empty-middle"} {
		packed, err := os.ReadFile("testdata/" + name + ".bz2")
		if err != nil {
			f.Fatal(err)
		}
		f.Add(packed)
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		limits := WithLimits(Limits{MaxTotalSize: 1 << 21})
		got, err := Decompress(nil, in, limits, WithoutChecksum())
		streamed, err2 := io.ReadAll(NewReader(iotest.HalfReader(bytes.NewReader(in)), limits, WithoutChecksum()))
		if (err == nil) != (err2 == nil) || err == nil && !bytes.Equal(got, streamed) {
			t.Fatalf("one call: %d bytes, %v; streaming: %d bytes, %v", len(got), err, len(streamed), err2)
		}
	})
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte(nil), byte(1))
	f.Add([]byte("abababababab"), byte(9))
	f.Add(bytes.Repeat([]byte{7}, 700), byte(3))
	f.Fuzz(func(t *testing.T, in []byte, level byte) {
		packed, err := Compress(nil, in, 1+int(level%9))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decompress(nil, packed)
		if err != nil || !bytes.Equal(got, in) {
			t.Fatal(len(got), err)
		}
	})
}
