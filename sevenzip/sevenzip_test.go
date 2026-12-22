package sevenzip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type item struct {
	h    Header
	data []byte
}

func sample() []item {
	rng := rand.New(rand.NewPCG(1, 2))
	noise := make([]byte, 20000)
	for i := range noise {
		noise[i] = byte(rng.Uint32())
	}
	elf := append([]byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x3e\x00"), bytes.Repeat([]byte{0xE8, 1, 2, 0, 0, 0x90}, 2000)...)
	t := time.Date(2020, 5, 6, 7, 8, 9, 123456700, time.UTC)
	return []item{
		{Header{Name: "dir", Type: TypeDir, UnixMode: 0o755, Modified: t}, nil},
		{Header{Name: "dir/text.txt", UnixMode: 0o644, Modified: t}, []byte(strings.Repeat("the quick brown fox ", 3000))},
		{Header{Name: "empty"}, nil},
		{Header{Name: "noise.bin", Created: t, Accessed: t}, noise},
		{Header{Name: "program"}, elf},
		{Header{Name: "link", Type: TypeSymlink, Linkname: "dir/text.txt"}, nil},
		{Header{Name: "žluťoučký/𝄞"}, []byte("x")},
	}
}

func build(t testing.TB, items []item, opts ...WriterOption) []byte {
	t.Helper()
	var out bytes.Buffer
	w := NewWriter(&out, opts...)
	for _, it := range items {
		if err := w.Add(&it.h, it.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func check(t *testing.T, archive []byte, items []item, opts ...ReaderOption) {
	t.Helper()
	r, err := OpenBytes(archive, opts...)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		want := items[i]
		i++
		if e.Name != want.h.Name || e.Type != want.h.Type || e.Linkname != want.h.Linkname {
			t.Fatalf("entry %q %v %q, want %q %v %q", e.Name, e.Type, e.Linkname, want.h.Name, want.h.Type, want.h.Linkname)
		}
		if !e.Modified.Equal(want.h.Modified) || !e.Created.Equal(want.h.Created) || !e.Accessed.Equal(want.h.Accessed) {
			t.Fatalf("%q: times differ", e.Name)
		}
		got, err := e.Append(nil)
		if err != nil {
			t.Fatalf("%q: %v", e.Name, err)
		}
		content := want.data
		if e.Type == TypeSymlink {
			content = []byte(want.h.Linkname)
		}
		if !bytes.Equal(got, content) {
			t.Fatalf("%q: content differs", e.Name)
		}
	}
	if i != len(items) {
		t.Fatalf("%d entries, want %d", i, len(items))
	}
}

var methods = []Method{Copy, LZMA, LZMA2, Deflate, Deflate64, BZip2, PPMd, Zstandard}

func TestRoundTrip(t *testing.T) {
	items := sample()
	for _, m := range methods {
		for _, level := range []int{1, 5, 9} {
			check(t, build(t, items, WithMethod(m), WithLevel(level)), items)
		}
		check(t, build(t, items, WithMethod(m), WithoutSolid(), WithoutHeaderEncoding()), items)
		check(t, build(t, items, WithMethod(m), WithEncryption("secret"), WithKeyDerivationPower(4)), items, WithPassword("secret"))
	}
	for f := FilterNone; f <= FilterRISCV; f++ {
		check(t, build(t, items, WithFilter(f), WithDeltaDistance(3)), items)
		check(t, build(t, items, WithFilter(f), WithMethod(Copy)), items)
	}
}

// A solid folder larger than what is held back to size the compressor.
func TestLargeFolder(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), (holdBack+1<<20)/16)
	items := []item{{Header{Name: "a"}, big}, {Header{Name: "b"}, big[:100]}}
	for _, m := range []Method{LZMA, LZMA2, PPMd} {
		check(t, build(t, items, WithMethod(m), WithLevel(1)), items)
	}
}

func TestDeterminism(t *testing.T) {
	items := sample()
	for _, m := range methods {
		want := build(t, items, WithMethod(m))
		old := runtime.GOMAXPROCS(1)
		var out bytes.Buffer
		w := NewWriter(&out, WithMethod(m))
		for _, it := range items {
			if it.h.Type == TypeSymlink {
				it.data = []byte(it.h.Linkname)
			}
			it.h.Size = int64(len(it.data))
			e, err := w.Create(&it.h)
			if err != nil {
				t.Fatal(err)
			}
			for p := it.data; len(p) > 0; {
				n := min(len(p), 777)
				if _, err := e.Write(p[:n]); err != nil {
					t.Fatal(err)
				}
				p = p[n:]
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		runtime.GOMAXPROCS(old)
		if !bytes.Equal(out.Bytes(), want) {
			t.Errorf("%v: streaming in pieces gives other bytes", m)
		}
	}
}

func TestSeekableOutputMatches(t *testing.T) {
	items := sample()
	path := filepath.Join(t.TempDir(), "a.7z")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("before")
	w := NewWriter(f)
	for _, it := range items {
		if err := w.Add(&it.h, it.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.WriteString("after")
	// The caller's file stays open: Close above did not close it.
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "before" + string(build(t, items)) + "after"; string(got) != want {
		t.Error("seekable output differs from buffered")
	}

	a, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	w = NewWriter(a)
	if err := w.Add(&Header{Name: "a"}, []byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Error("an output opened for appending was accepted")
	}
}

type closeSpy struct {
	bytes.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestCloseLeavesSource(t *testing.T) {
	b := build(t, sample())
	src := &closeSpy{Reader: *bytes.NewReader(b)}
	r, err := NewReader(src, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || src.closed {
		t.Fatal("Close closed the caller's source", err)
	}
}

func TestConcurrentReads(t *testing.T) {
	items := sample()
	r, err := OpenBytes(build(t, items, WithEncryption("p"), WithKeyDerivationPower(2)), WithPassword("p"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i := 0
			for e := range r.Entries() {
				if i%2 == n%2 && e.Type == TypeFile {
					got, err := e.Append(nil)
					if err != nil || !bytes.Equal(got, items[i].data) {
						t.Error(e.Name, err)
					}
				}
				i++
			}
		}()
	}
	wg.Wait()
}

func TestSeek(t *testing.T) {
	items := sample()
	r, err := OpenBytes(build(t, items))
	if err != nil {
		t.Fatal(err)
	}
	for e := range r.Entries() {
		if e.Name != "noise.bin" {
			continue
		}
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		for _, off := range []int64{15000, 10, 0, 19990} {
			if _, err := rc.(io.Seeker).Seek(off, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 10)
			if _, err := io.ReadFull(rc, b); err != nil || !bytes.Equal(b, items[3].data[off:off+10]) {
				t.Fatal(off, err)
			}
		}
	}
}

func TestPasswords(t *testing.T) {
	items := sample()
	b := build(t, items, WithEncryption("secret"), WithKeyDerivationPower(3))
	for password, wrong := range map[string]bool{"": false, "Secret": true} {
		_, err := OpenBytes(b, WithPassword(password))
		var pe *PasswordError
		if !errors.As(err, &pe) || pe.Wrong != wrong {
			t.Errorf("password %q: %v", password, err)
		}
	}
	b = build(t, items, WithEncryption("secret"), WithKeyDerivationPower(3), WithoutHeaderEncryption())
	for _, password := range []string{"", "Secret"} {
		r, err := OpenBytes(b, WithPassword(password))
		if err != nil {
			t.Fatal(err)
		}
		for e := range r.Entries() {
			if e.Name == "noise.bin" {
				if _, err := e.Append(nil); !errors.Is(err, ErrPassword) {
					t.Errorf("password %q: %v", password, err)
				}
			}
		}
	}
	// Two archives of the same content do not share their vectors.
	if bytes.Equal(build(t, items, WithEncryption("p"), WithKeyDerivationPower(1)), build(t, items, WithEncryption("p"), WithKeyDerivationPower(1))) {
		t.Error("initialisation vectors repeat")
	}
}

// wrap makes an archive of packed data and a plain header with correct CRCs.
func wrap(packed, header []byte) []byte {
	le := binary.LittleEndian
	h := []byte(signature + "\x00\x04")
	start := le.AppendUint64(le.AppendUint64(nil, uint64(len(packed))), uint64(len(header)))
	start = le.AppendUint32(start, crc32.ChecksumIEEE(header))
	h = le.AppendUint32(h, crc32.ChecksumIEEE(start))
	return append(append(append(h, start...), packed...), header...)
}

// oneFolder is a header with one file in one folder of the given coders.
func oneFolder(packed []byte, size int64, coders ...Coder) []byte {
	w := &Writer{packs: []int64{int64(len(packed))}, files: []wfile{{name: []byte{'a', 0}}}}
	f := wfolder{coders: coders, sizes: []int64{size}, crcs: []uint32{0}}
	for range coders {
		f.unpack = append(f.unpack, size)
	}
	w.folders = []wfolder{f}
	return wrap(packed, w.header())
}

func readAll(b []byte, opts ...ReaderOption) error {
	r, err := OpenBytes(b, opts...)
	if err != nil {
		return err
	}
	for e := range r.Entries() {
		rc, err := e.Open()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func TestLimits(t *testing.T) {
	items := sample()
	plain := build(t, items)
	coder := func(m Method, props ...byte) Coder { return Coder{Method: m, Properties: props} }
	chain := make([]Coder, 33)
	for _, tt := range []struct {
		name  string
		b     []byte
		opt   ReaderOption
		limit string
	}{
		{"entries", plain, WithLimits(Limits{MaxEntries: 3}), "MaxEntries"},
		{"entry size", plain, WithLimits(Limits{MaxEntrySize: 100}), "MaxEntrySize"},
		{"total", plain, WithLimits(Limits{MaxTotalSize: 70000}), "MaxTotalSize"},
		{"name length", plain, WithLimits(Limits{MaxNameLength: 8}), "MaxNameLength"},
		{"depth of a directory", build(t, []item{{Header{Name: "a/b/c", Type: TypeDir}, nil}}), WithLimits(Limits{MaxNameDepth: 2}), "MaxNameDepth"},
		{"header size", plain, WithMaxHeaderSize(16), "MaxHeaderSize"},
		{"coders", oneFolder([]byte("x"), 1, chain...), nil, "MaxCodersPerFolder"},
		{"dictionary", oneFolder([]byte("x"), 1, coder(LZMA2, 40)), nil, "MaxWindowSize"},
		{"dictionaries together", oneFolder([]byte("x"), 1, coder(LZMA2, 28), coder(LZMA2, 28)), nil, "MaxWindowSize"},
		{"model memory", oneFolder([]byte("x"), 1, coder(PPMd, 6, 0, 0, 0, 0x20)), nil, "MaxMemory"},
		{"key power", oneFolder(make([]byte, 16), 16, coder(AES, 0x40|40, 0x0F, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)), WithPassword("p"), "MaxKeyDerivationPower"},
	} {
		opts := []ReaderOption{}
		if tt.opt != nil {
			opts = append(opts, tt.opt)
		}
		var le *LimitError
		if err := readAll(tt.b, opts...); !errors.As(err, &le) || le.Limit != tt.limit {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestExpansionRatio(t *testing.T) {
	b := build(t, []item{{Header{Name: "zeros"}, make([]byte, 40<<20)}}, WithLevel(1))
	if err := readAll(b); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if err := readAll(b, WithLimits(Limits{MaxExpansionRatio: Unlimited})); err != nil {
		t.Error(err)
	}
}

func TestDamage(t *testing.T) {
	b := build(t, sample(), WithMethod(Copy), WithoutHeaderEncoding())
	bad := bytes.Clone(b)
	bad[signatureSize+100] ^= 1
	if err := readAll(bad); !errors.Is(err, ErrChecksum) {
		t.Error(err)
	}
	if err := readAll(bad, WithoutChecksum()); err != nil {
		t.Error(err)
	}
	for _, n := range []int{0, 31, 32, len(b) / 2, len(b) - 1} {
		if err := readAll(b[:n]); !errors.Is(err, ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	// A coder loop beside the output.
	loop := []byte{idHeader, idMainStreamsInfo, idUnpackInfo, idFolder, 1, 0,
		3, 1, 0, 1, 0, 1, 0, 2, 1, 2, 2, 1, idCodersUnpackSize, 0, 0, 0, idEnd, idEnd, idEnd}
	if err := readAll(wrap(nil, loop)); !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
	if err := readAll(oneFolder([]byte("x"), 1, Coder{Method: BCJ2})); !errors.Is(err, ErrUnsupported) {
		t.Error(err)
	}
	if err := readAll(oneFolder([]byte("x"), 2, Coder{Method: Copy})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error(err)
	}
}

// Zstandard is read under the ID without its leading byte as well.
func TestShortZstandardID(t *testing.T) {
	items := []item{{Header{Name: "a"}, []byte(strings.Repeat("short id ", 100))}}
	b := build(t, items, WithMethod(Zstandard), WithoutHeaderEncoding())
	at := bytes.LastIndex(b, []byte{4, 0x04, 0xF7, 0x11, 0x01})
	if at < 0 {
		t.Fatal("no Zstandard coder")
	}
	header := signatureSize + int(binary.LittleEndian.Uint64(b[12:]))
	short := append(append(append([]byte{}, b[header:at]...), 3, 0xF7, 0x11, 0x01), b[at+5:]...)
	check(t, wrap(b[signatureSize:header], short), items)
}

func TestContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := build(t, sample())
	if _, err := NewReaderContext(ctx, bytes.NewReader(b), int64(len(b))); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	w := NewWriter(io.Discard)
	if err := w.AddContext(ctx, &Header{Name: "a"}, nil); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if err := w.CloseContext(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestWriterRefusals(t *testing.T) {
	w := NewWriter(io.Discard)
	for _, h := range []Header{{Name: ""}, {Name: "a\x00"}, {Name: "a", Modified: time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)}} {
		if err := w.Add(&h, nil); !errors.Is(err, ErrHeader) {
			t.Errorf("%q: %v", h.Name, err)
		}
	}
	if err := w.Add(&Header{Name: "a", Type: TypeFifo}, nil); !errors.Is(err, ErrUnsupported) {
		t.Error(err)
	}
	e, err := w.Create(&Header{Name: "a", Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.Write([]byte("a"))
	if err := w.Close(); !errors.Is(err, ErrSize) {
		t.Error(err)
	}
	var out bytes.Buffer
	w = NewWriter(&out, WithMaxBufferedSize(64))
	err = w.Add(&Header{Name: "a"}, sample()[3].data)
	if err == nil {
		err = w.Close()
	}
	if !errors.Is(err, ErrLimit) || out.Len() != 0 {
		t.Error(err)
	}
}

func FuzzReader(f *testing.F) {
	items := sample()[:4]
	items[3].data = items[3].data[:200]
	items[1].data = items[1].data[:300]
	for _, m := range methods {
		f.Add(build(f, items, WithMethod(m)))
	}
	f.Add(build(f, items, WithEncryption("p"), WithKeyDerivationPower(1)))
	f.Fuzz(func(t *testing.T, b []byte) { fuzzRead(b) })
}

func fuzzRead(b []byte) {
	_ = readAll(b, WithPassword("p"), WithMaxKeyDerivationPower(8), WithLimits(Limits{MaxEntries: 100,
		MaxTotalSize: 1 << 20, MaxWindowSize: 1 << 20, MaxMemory: 1 << 20}))
}

// FuzzHeader gets past the CRCs to the header parser.
func FuzzHeader(f *testing.F) {
	items := sample()[:3]
	items[1].data = items[1].data[:100]
	for _, opts := range [][]WriterOption{{}, {WithoutSolid(), WithFilter(FilterDelta)}, {WithMethod(Copy)}} {
		b := build(f, items, append(opts, WithoutHeaderEncoding())...)
		at := signatureSize + binary.LittleEndian.Uint64(b[12:])
		f.Add(b[signatureSize:at], b[at:])
		b = build(f, items, opts...)
		at = signatureSize + binary.LittleEndian.Uint64(b[12:])
		f.Add(b[signatureSize:at], b[at:])
	}
	f.Fuzz(func(t *testing.T, packed, header []byte) { fuzzRead(wrap(packed, header)) })
}

// FuzzFolder drives the coder graph alone.
func FuzzFolder(f *testing.F) {
	f.Add([]byte{1, 1, 0})
	f.Add(appendFolder(nil, []Coder{{Method: AES, Properties: []byte{1, 2}}, {Method: LZMA2, Properties: []byte{3}}, {Method: BCJX86}}))
	f.Add([]byte{2, 0x14, 3, 3, 1, 0x1B, 4, 1, 1, 0, 0, 1, 1, 2, 3, 4})
	f.Fuzz(func(t *testing.T, b []byte) {
		p := &parser{b: b, cfg: &readerConfig{}}
		var folder Folder
		p.folder(&folder)
		if p.err == nil && len(folder.UnpackSizes) == 0 {
			t.Error("a folder without outputs was accepted")
		}
	})
}
