package lz4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/internal/xxhash"
)

// records is log-like text with matches at many distances.
func records(n int) []byte {
	r := rand.New(rand.NewPCG(1, 2))
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%06d user=%03d path=/item/%d status=%d\n", i, r.IntN(256), r.IntN(40), 200+r.IntN(3))
	}
	return b.Bytes()[:n]
}

func random(n int) []byte {
	r := rand.New(rand.NewPCG(3, 4))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// mixed alternates runs, repeats from far back and noise.
func mixed(n int) []byte {
	r := rand.New(rand.NewPCG(5, 6))
	var b []byte
	for len(b) < n {
		switch k := 1 + r.IntN(600); r.IntN(4) {
		case 0:
			b = append(b, random(k)...)
		case 1:
			b = append(b, bytes.Repeat([]byte("ab\x00"[:1+r.IntN(3)]), k)...)
		default:
			if len(b) > k {
				at := len(b) - k - r.IntN(min(len(b)-k, 70000))
				b = append(b, b[at:at+k]...)
			} else {
				b = append(b, byte(k))
			}
		}
	}
	return b[:n]
}

var inputs = map[string][]byte{
	"empty": nil, "one": {7}, "twelve": []byte("aaaaaaaaaaaa"), "thirteen": []byte("aaaaaaaaaaaaa"),
	"records": records(300_000), "random": random(70_000), "zeros": make([]byte, 200_000),
	"mixed": mixed(400_000),
}

var levels = []int{MinLevel, -5, 1, 2, 3, 9, 10, MaxLevel}

var shapes = map[string][]WriterOption{
	"default": nil,
	"small":   {WithBlockSize(64 << 10), WithBlockChecksum()},
	"linked":  {WithBlockSize(64 << 10), WithLinkedBlocks()},
}

func writeInPieces(t *testing.T, data []byte, chunk, level int, opts ...WriterOption) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, level, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(data); i += chunk {
		if _, err := w.Write(data[i:min(len(data), i+chunk)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestRoundTrip(t *testing.T) {
	dict := NewDictionary(records(100_000)[30_000:], 0)
	for name, data := range inputs {
		for _, level := range levels {
			for shape, opts := range shapes {
				for _, withDict := range []bool{false, true} {
					what := fmt.Sprintf("%s level %d %s dictionary %v", name, level, shape, withDict)
					var ropts []ReaderOption
					wopts := opts
					if withDict {
						wopts = append([]WriterOption{WithWriterDictionary(dict)}, opts...)
						ropts = []ReaderOption{WithDictionary(dict)}
					}
					whole, err := Compress(nil, data, level, wopts...)
					if err != nil {
						t.Fatal(what, err)
					}
					if len(whole) > CompressBound(len(data), wopts...) {
						t.Error(what, "over the bound")
					}
					got, err := Decompress([]byte("x"), whole, ropts...)
					if err != nil || !bytes.Equal(got[1:], data) || got[0] != 'x' {
						t.Fatal(what, "one-shot:", err)
					}
					// The writer's bytes are Compress's without the content size,
					// however the input is split.
					bare, _ := Compress(nil, data, level, append([]WriterOption{WithoutContentSize()}, wopts...)...)
					for _, chunk := range []int{1000, 65536, 1 << 20} {
						if !bytes.Equal(writeInPieces(t, data, chunk, level, wopts...), bare) {
							t.Fatal(what, "writer differs from Compress in pieces of", chunk)
						}
					}
					r := NewReader(iotest.HalfReader(bytes.NewReader(whole)), ropts...)
					got, err = io.ReadAll(r)
					if err != nil || !bytes.Equal(got, data) || r.Frames() != 1 || r.InputOffset() != int64(len(whole)) {
						t.Fatal(what, "reader:", err)
					}
				}
			}
		}
	}
}

func TestRepeatable(t *testing.T) {
	data := mixed(500_000)
	for _, level := range levels {
		want, _ := Compress(nil, data, level, WithLinkedBlocks(), WithBlockSize(64<<10))
		for _, procs := range []int{1, 4} {
			old := runtime.GOMAXPROCS(procs)
			// Other input in between leaves stale entries in pooled tables.
			Compress(nil, records(100_000), level)
			got, _ := Compress(nil, data, level, WithLinkedBlocks(), WithBlockSize(64<<10))
			runtime.GOMAXPROCS(old)
			if !bytes.Equal(got, want) {
				t.Fatal("level", level, "differs on reuse")
			}
		}
	}
}

func TestBlocks(t *testing.T) {
	dict := NewDictionary(records(50_000), 0)
	for name, data := range inputs {
		for _, level := range levels {
			for _, d := range []*Dictionary{nil, dict} {
				what := fmt.Sprintf("%s level %d dictionary %v", name, level, d != nil)
				e, err := NewBlockEncoder(level, WithWriterDictionary(d))
				if err != nil {
					t.Fatal(err)
				}
				e.Append(nil, mixed(5000))
				block, _ := e.Append(nil, data)
				fresh, _ := CompressBlock(nil, data, level, WithWriterDictionary(d))
				if !bytes.Equal(block, fresh) || len(block) > CompressBlockBound(len(data)) {
					t.Fatal(what, "reused encoder differs, or over the bound")
				}
				got, err := DecompressBlock(nil, block, WithDictionary(d))
				if err != nil || !bytes.Equal(got, data) {
					t.Fatal(what, err)
				}
				if n, err := DecodedBlockSize(block, WithDictionary(d)); n != len(data) || err != nil {
					t.Fatal(what, n, err)
				}
				prefixed, _ := CompressPrefixedBlock(nil, data, level, WithWriterDictionary(d))
				got, err = DecompressPrefixedBlock(nil, prefixed, WithDictionary(d))
				if size, _, ok := PrefixedBlockSize(prefixed); !ok || size != int64(len(data)) || err != nil || !bytes.Equal(got, data) {
					t.Fatal(what, "prefixed:", err)
				}
			}
		}
	}
}

func TestFlush(t *testing.T) {
	data := records(100_000)
	var out bytes.Buffer
	w, _ := NewWriter(&out, 9, WithLinkedBlocks())
	for i := 0; i < len(data); i += 100 {
		w.Write(data[i : i+100])
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if i%9000 != 0 {
			continue
		}
		got, err := io.ReadAll(NewReader(bytes.NewReader(out.Bytes())))
		if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, ErrFormat) || !bytes.Equal(got, data[:i+100]) {
			t.Fatal("after flush at", i, len(got), err)
		}
	}
	w.Close()
	got, err := Decompress(nil, out.Bytes())
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal(err)
	}
}

type closeRecorder struct {
	bytes.Buffer
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestCloseLeavesStreamOpen(t *testing.T) {
	var c closeRecorder
	w, _ := NewWriter(&c, 1)
	w.Write([]byte("data"))
	if err := errors.Join(w.Close(), w.Close()); err != nil || c.closed {
		t.Fatal(err, c.closed)
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Error("write after close")
	}
	// A second frame on the same stream after Reset.
	w.Reset(&c)
	w.Write([]byte("more"))
	w.Close()
	r := NewReader(&c)
	got, err := io.ReadAll(r)
	if string(got) != "datamore" || err != nil || r.Close() != nil || c.closed {
		t.Fatal(string(got), err)
	}
}

// frameOf builds a frame by hand from a descriptor and raw block fields.
func frameOf(flags, bd byte, rest []byte, parts ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, frameMagic)
	desc := append([]byte{flags, bd}, rest...)
	b = append(b, desc...)
	b = append(b, byte(xxhash.Sum32(desc, 0)>>8))
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

// Every limit refuses one byte too many, in both decoders, and admits the exact
// amount.
func TestLimits(t *testing.T) {
	data := records(200_000)
	sized, _ := Compress(nil, data, 1, WithBlockSize(64<<10))
	unsized := writeInPieces(t, data, 999, 1, WithBlockSize(64<<10))
	legacy := append(le32(legacyMagic), le32(2)...)
	legacy = append(legacy, 0x10, 'a')
	skip := append(le32(skippableMagic), le32(100)...)
	skip = append(skip, make([]byte, 100)...)
	skip = append(skip, sized...)
	two := append(append([]byte{}, unsized...), unsized...)

	check := func(name, limit string, src []byte, opts ...ReaderOption) {
		t.Helper()
		_, err1 := Decompress(nil, src, opts...)
		_, err2 := io.ReadAll(NewReader(bytes.NewReader(src), opts...))
		for _, err := range []error{err1, err2} {
			var le *LimitError
			if limit == "" {
				if err != nil {
					t.Error(name, err)
				}
			} else if !errors.As(err, &le) || le.Limit != limit || !errors.Is(err, ErrLimit) {
				t.Errorf("%s: %v, want %s", name, err, limit)
			}
		}
	}
	total := func(n int64) ReaderOption { return WithLimits(Limits{MaxTotalSize: n}) }
	window := func(n int64) ReaderOption { return WithLimits(Limits{MaxWindowSize: n}) }
	check("declared size", "MaxTotalSize", sized, total(199_999))
	check("declared size exact", "", sized, total(200_000))
	check("undeclared size", "MaxTotalSize", unsized, total(199_999))
	check("undeclared size exact", "", unsized, total(200_000))
	check("all frames together", "MaxTotalSize", two, total(399_999))
	check("block size", "MaxWindowSize", sized, window(65535))
	check("block size exact", "", sized, window(65536))
	check("legacy block size", "MaxWindowSize", legacy, window(4<<20))
	check("legacy output", "MaxTotalSize", append(append([]byte{}, sized...), legacy...), total(200_000))
	handle := WithSkippableHandler(func(int, []byte) error { return nil })
	check("skippable", "MaxSkippableSize", skip, handle, WithMaxSkippableSize(99))
	check("skippable exact", "", skip, handle, WithMaxSkippableSize(100))
	check("skippable not held", "", skip, WithMaxSkippableSize(99))
	// A default 1 GiB limit refuses a larger declared size before allocating.
	huge := frameOf(flagVersion|flagIndependent|flagContentSize, 0x40, binary.LittleEndian.AppendUint64(nil, 1<<40), le32(0))
	check("huge declared size", "MaxTotalSize", huge)

	block, _ := CompressBlock(nil, data, 1)
	for _, f := range []func() error{
		func() error { _, err := DecompressBlock(nil, block, total(199_999)); return err },
		func() error { _, err := DecodedBlockSize(block, total(199_999)); return err },
		func() error {
			p, _ := CompressPrefixedBlock(nil, data, 1)
			_, err := DecompressPrefixedBlock(nil, p, total(199_999))
			return err
		},
		func() error {
			zeros, _ := CompressBlock(nil, make([]byte, defaultMaxBlockOutput+1), 1)
			_, err := DecompressBlock(nil, zeros)
			return err
		},
	} {
		if err := f(); !errors.Is(err, ErrLimit) {
			t.Error("block limit:", err)
		}
	}
}

func TestDictionarySelection(t *testing.T) {
	data := records(5000)
	content := records(3000)
	seven, other := NewDictionary(content, 7), NewDictionary(content, 42)
	named, _ := Compress(nil, data, 9, WithWriterDictionary(seven))
	unnamed, _ := Compress(nil, data, 9, WithWriterDictionary(NewDictionary(content, 0)))
	for name, c := range map[string]struct {
		src  []byte
		opts []ReaderOption
		ok   bool
	}{
		"default with the id":  {named, []ReaderOption{WithDictionary(seven)}, true},
		"default without id":   {named, []ReaderOption{WithDictionary(NewDictionary(content, 0))}, true},
		"listed":               {named, []ReaderOption{WithDictionaries(other, seven)}, true},
		"default with another": {named, []ReaderOption{WithDictionary(other)}, false},
		"not listed":           {named, []ReaderOption{WithDictionaries(other)}, false},
		"missing":              {named, nil, false},
		"unnamed frame":        {unnamed, []ReaderOption{WithDictionary(other)}, true},
	} {
		got, err := Decompress(nil, c.src, c.opts...)
		var de *DictionaryError
		if c.ok && (err != nil || !bytes.Equal(got, data)) || !c.ok && (!errors.As(err, &de) || de.ID != 7) {
			t.Error(name, err)
		}
	}
}

func TestContentSize(t *testing.T) {
	data := []byte("some content")
	for _, n := range []int64{int64(len(data)) - 1, int64(len(data)) + 1} {
		if _, err := Compress(nil, data, 1, WithContentSize(n)); !errors.Is(err, ErrContentSize) {
			t.Error(n, err)
		}
		w, _ := NewWriter(io.Discard, 1, WithContentSize(n))
		_, err := w.Write(data)
		if err == nil {
			err = w.Close()
		}
		if !errors.Is(err, ErrContentSize) {
			t.Error(n, err)
		}
	}
	for _, level := range []int{MinLevel - 1, MaxLevel + 1} {
		if _, err := NewWriter(io.Discard, level); err == nil {
			t.Error("level", level)
		}
	}
	if _, err := Compress(nil, data, 1, WithBlockSize(1000)); err == nil {
		t.Error("block size")
	}
}

func TestInvalidBlocks(t *testing.T) {
	for name, b := range map[string]string{
		"empty":                 "",
		"literals past the end": "\x50ab",
		"unterminated length":   "\xf0\xff",
		"offset cut":            "\x10a\x01",
		"offset zero":           "\x10a\x00\x00\x50bcdef",
		"offset before start":   "\x10a\x02\x00\x50bcdef",
		"ends with a match":     "\x10a\x01\x00",
		"four last literals":    "\x1fa\x01\x00\x00\x40bcde",
		"match too near end":    "\x10a\x01\x00\x50bcdef",
	} {
		if _, err := DecompressBlock(nil, []byte(b)); !errors.Is(err, ErrFormat) {
			t.Error(name, err)
		}
		if _, err := DecodedBlockSize([]byte(b)); !errors.Is(err, ErrFormat) {
			t.Error("measure", name, err)
		}
	}
}

// Truncating or damaging a frame anywhere is an error or, for damage that no
// checksum covers, at least not a panic.
func TestDamage(t *testing.T) {
	frame, _ := Compress(nil, records(3000), 9, WithBlockSize(64<<10), WithBlockChecksum())
	for n := range frame {
		if _, err := Decompress(nil, frame[:n]); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("cut at", n, err)
		}
		if _, err := io.ReadAll(NewReader(bytes.NewReader(frame[:n]))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("reader cut at", n, err)
		}
		bad := bytes.Clone(frame)
		bad[n] ^= 0x41
		if _, err := Decompress(nil, bad); err == nil {
			t.Fatal("damage at", n, "not noticed")
		}
		Decompress(nil, bad, WithoutChecksum())
		io.ReadAll(NewReader(bytes.NewReader(bad), WithoutChecksum()))
	}
}

func TestTrainDictionary(t *testing.T) {
	text := records(400_000)
	var samples [][]byte
	for i := 0; i+200 <= len(text); i += 200 {
		samples = append(samples, text[i:i+200])
	}
	d, err := TrainDictionary(samples, 4096, 5)
	if err != nil || d.ID() != 5 || len(d.Bytes()) > 4096 {
		t.Fatal(err)
	}
	again, _ := TrainDictionary(samples, 4096, 5)
	record := records(500_000)[450_000:450_200]
	plain, _ := CompressBlock(nil, record, 9)
	with, _ := CompressBlock(nil, record, 9, WithWriterDictionary(d))
	if !bytes.Equal(d.Bytes(), again.Bytes()) || len(with)*10 > len(plain)*8 {
		t.Fatal("dictionary gives", len(with), "against", len(plain))
	}
	if _, err := TrainDictionary(nil, 4096, 0); err == nil {
		t.Error("no samples")
	}
}

// Interoperation with the lz4 tool, an independent implementation.
func TestTool(t *testing.T) {
	tool, err := exec.LookPath("lz4")
	if err != nil {
		t.Skip("no lz4 tool")
	}
	run := func(in []byte, args ...string) []byte {
		t.Helper()
		var out, stderr bytes.Buffer
		cmd := exec.Command(tool, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(args, err, stderr.String())
		}
		return out.Bytes()
	}
	content := records(90_000)[20_000:]
	path := filepath.Join(t.TempDir(), "dictionary")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	dict := NewDictionary(content, 0)
	for name, data := range inputs {
		for _, level := range []int{-5, 1, 9, 12} {
			for shape, opts := range shapes {
				ours, _ := Compress(nil, data, level, opts...)
				if !bytes.Equal(run(ours, "-d", "-c"), data) {
					t.Fatal("lz4 reads", name, level, shape, "differently")
				}
			}
			ours, _ := Compress(nil, data, level, WithWriterDictionary(dict), WithBlockSize(64<<10))
			if !bytes.Equal(run(ours, "-d", "-c", "-D", path), data) {
				t.Fatal("lz4 -D reads", name, level, "differently")
			}
		}
		for _, args := range [][]string{
			{"--fast=3"}, {"-1"}, {"-9", "-B4", "-BX"}, {"-12", "-BD", "-B5"}, {"-1", "--content-size"}, {"-l"},
			{"-9", "-D", path}, {"-1", "-BD", "-B4", "-D", path},
		} {
			theirs := run(data, append([]string{"-c"}, args...)...)
			var opts []ReaderOption
			if args[len(args)-1] == path {
				opts = append(opts, WithDictionary(dict))
			}
			got, err := Decompress(nil, theirs, opts...)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal(name, args, err)
			}
			got, err = io.ReadAll(NewReader(bytes.NewReader(theirs), opts...))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("reader", name, args, err)
			}
		}
	}
}

func FuzzDecompress(f *testing.F) {
	for _, opts := range shapes {
		b, _ := Compress(nil, mixed(3000), 9, opts...)
		f.Add(b)
	}
	f.Add(append(le32(legacyMagic), 2, 0, 0, 0, 0x10, 'a'))
	f.Add(append(le32(skippableMagic+3), 1, 0, 0, 0, 9))
	f.Fuzz(func(t *testing.T, src []byte) {
		limit := WithLimits(Limits{MaxTotalSize: 1 << 20})
		one, err1 := Decompress(nil, src, limit)
		two, err2 := io.ReadAll(NewReader(bytes.NewReader(src), limit))
		if (err1 == nil) != (err2 == nil) || err1 == nil && !bytes.Equal(one, two) {
			t.Fatalf("one-shot %v, reader %v", err1, err2)
		}
		ParseHeader(src)
		DecodedSize(src)
	})
}

func FuzzDecompressBlock(f *testing.F) {
	b, _ := CompressBlock(nil, mixed(3000), 9)
	f.Add(b, []byte("history"))
	f.Add([]byte("\x10a\x01\x00\xc0bcdefghijklm"), []byte(nil))
	f.Fuzz(func(t *testing.T, src, history []byte) {
		opts := []ReaderOption{WithDictionary(NewDictionary(history, 0)), WithLimits(Limits{MaxTotalSize: 1 << 20})}
		got, err := DecompressBlock(nil, src, opts...)
		n, err2 := DecodedBlockSize(src, opts...)
		if (err == nil) != (err2 == nil) || err == nil && n != len(got) {
			t.Fatalf("decode %d %v, measure %d %v", len(got), err, n, err2)
		}
		DecompressPrefixedBlock(nil, src, opts...)
	})
}

func FuzzRoundTrip(f *testing.F) {
	f.Add(mixed(2000), 9, 100)
	f.Add(records(500), 12, 1)
	f.Add([]byte{}, -3, 7)
	f.Fuzz(func(t *testing.T, data []byte, level, split int) {
		level = max(MinLevel, min(MaxLevel, level))
		split = max(0, min(len(data), split))
		dict := NewDictionary(data[:split], 0)
		b, err := CompressBlock(nil, data[split:], level, WithWriterDictionary(dict))
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecompressBlock(nil, b, WithDictionary(dict))
		if err != nil || !bytes.Equal(got, data[split:]) {
			t.Fatal(err)
		}
	})
}
