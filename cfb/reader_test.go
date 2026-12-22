package cfb_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/cfb"
)

// sample holds streams on both sides of the mini stream cutoff.
func sample() *node {
	return storage("",
		stream("empty", nil),
		stream("one", []byte{7}),
		stream("mini", pattern(4095, 3)),
		stream("large", pattern(4096, 4)),
		stream("larger", pattern(30_000, 5)),
		storage("deep", storage("er", stream("leaf", pattern(70, 6)))),
	)
}

// check compares everything under e with what it was built from.
func check(t *testing.T, e *cfb.Entry, n *node) {
	t.Helper()
	if got := len(slices.Collect(e.Children())); got != len(n.kids) {
		t.Fatalf("%q: %d children, want %d", e.Name, got, len(n.kids))
	}
	for _, k := range n.kids {
		c, ok := e.Child(strings.ToUpper(k.name))
		if !ok || c.Name != k.name || c.Parent() != e {
			t.Fatalf("%q: child %q not found", e.Name, k.name)
		}
		if !k.stream {
			check(t, c, k)
			continue
		}
		got, err := c.Append([]byte("x"))
		if err != nil || !bytes.Equal(got[1:], k.data) || c.Size != int64(len(k.data)) {
			t.Fatalf("%q: content differs (%v)", k.name, err)
		}
		r, err := c.Open()
		if err != nil {
			t.Fatal(err)
		}
		// TestReader reads in tiny steps: only for streams where that is quick.
		if len(k.data) <= 1<<16 {
			if err := iotest.TestReader(r, k.data); err != nil {
				t.Fatalf("%q: %v", k.name, err)
			}
		}
	}
}

func TestRead(t *testing.T) {
	for _, major := range []int{3, 4} {
		for _, tree := range []*node{sample(), message(), storage("")} {
			r, err := cfb.OpenBytes(build(major, tree).file)
			if err != nil {
				t.Fatal(err)
			}
			if h := r.Header(); h.MajorVersion != uint16(major) {
				t.Errorf("version %d, want %d", h.MajorVersion, major)
			}
			check(t, r.Root(), tree)
		}
	}
}

// A FAT of more than 109 sectors needs DIFAT sectors.
func TestDIFAT(t *testing.T) {
	tree := storage("", stream("big", pattern(8<<20, 9)))
	l := build(3, tree)
	r, err := cfb.OpenBytes(l.file)
	if err != nil {
		t.Fatal(err)
	}
	if r.Header().DIFATSectors == 0 {
		t.Fatal("no DIFAT sector")
	}
	check(t, r.Root(), tree)
}

func TestLookupAndAll(t *testing.T) {
	r, err := cfb.OpenBytes(build(3, message()).file)
	if err != nil {
		t.Fatal(err)
	}
	attached, err := r.Root().Lookup("__attach_version1.0_#00000000/__substg1.0_3701000D")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for p := range attached.All() {
		paths = append(paths, p)
	}
	if want := []string{"body", "__substg1.0_0037001F"}; !slices.Equal(paths, want) {
		t.Errorf("paths %q, want %q", paths, want)
	}
	for _, bad := range []string{"nope", "body/x", "\xff"} {
		if _, err := attached.OpenStream(bad); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if e, err := attached.Lookup(""); e != attached || err != nil {
		t.Error("the empty path is not the storage itself")
	}
	if _, ok := r.Root().Child("\x05summaryinformation"); !ok {
		t.Error("control character name not found")
	}
	// A storage opens as an empty stream.
	s, err := attached.Open()
	if err != nil || s.Size() != 0 {
		t.Error("storage is not empty:", err)
	}
	// Changing the exported fields does not mislead the reader.
	body, _ := attached.Child("body")
	body.Size, body.StartSector, body.RawName[0] = 1<<60, 12345, 'x'
	got, err := attached.Lookup("body")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := got.Append(nil); err != nil || !bytes.Equal(data, pattern(5000, 2)) {
		t.Error("content changed:", err)
	}
}

func TestSafeName(t *testing.T) {
	for name, want := range map[string]string{
		"\x05Summary": "%0005Summary",
		`a/b\c:d%e`:   "a%002Fb%005Cc%003Ad%0025e",
		".":           "%002E",
		"..":          "%002E%002E",
		"...":         "..%002E",
		"end ":        "end%0020",
		".x":          ".x",
		"😀é":          "😀é",
	} {
		r, err := cfb.OpenBytes(build(3, storage("", stream(name, nil))).file)
		if err != nil {
			t.Fatal(err)
		}
		for path, e := range r.Root().All() {
			if path != want || e.SafeName() != want {
				t.Errorf("%q: %q, want %q", name, path, want)
			}
		}
	}
}

func TestMetadata(t *testing.T) {
	root := storage("", &node{name: "s", modified: 133_500_000_123_456_789,
		clsid: [16]byte{6, 9, 2, 0, 0, 0, 0, 0, 0xC0, 0, 0, 0, 0, 0, 0, 0x46}})
	r, err := cfb.OpenBytes(build(3, root).file)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := r.Root().Child("s")
	if got := e.CLSID.String(); got != "{00020906-0000-0000-C000-000000000046}" {
		t.Error(got)
	}
	if got := e.Modified.Format("2006-01-02T15:04:05.999999999Z07:00"); got != "2024-01-17T21:20:12.3456789Z" {
		t.Error(got)
	}
	if !e.Created.IsZero() {
		t.Error("an unrecorded time is not zero")
	}
}

func TestLimits(t *testing.T) {
	file := build(3, sample()).file
	total := int64(1 + 4095 + 4096 + 30_000 + 70)
	for _, c := range []struct {
		name    string
		at      cfb.ReaderOption
		over    cfb.ReaderOption
		refused string
	}{
		{"entries", cfb.WithLimits(cfb.Limits{MaxEntries: 8}), cfb.WithLimits(cfb.Limits{MaxEntries: 7}), "MaxEntries"},
		{"entry size", cfb.WithLimits(cfb.Limits{MaxEntrySize: 30_000}), cfb.WithLimits(cfb.Limits{MaxEntrySize: 29_999}), "MaxEntrySize"},
		{"total size", cfb.WithLimits(cfb.Limits{MaxTotalSize: total}), cfb.WithLimits(cfb.Limits{MaxTotalSize: total - 1}), "MaxTotalSize"},
		{"path length", cfb.WithLimits(cfb.Limits{MaxNameLength: len("deep/er/leaf")}), cfb.WithLimits(cfb.Limits{MaxNameLength: len("deep/er/leaf") - 1}), "MaxNameLength"},
		{"depth", cfb.WithLimits(cfb.Limits{MaxNameDepth: 3}), cfb.WithLimits(cfb.Limits{MaxNameDepth: 2}), "MaxNameDepth"},
		{"directory", cfb.WithMaxDirectoryEntries(12), cfb.WithMaxDirectoryEntries(11), "MaxDirectoryEntries"},
	} {
		if _, err := cfb.OpenBytes(file, c.at); err != nil {
			t.Errorf("%s at the limit: %v", c.name, err)
		}
		_, err := cfb.OpenBytes(file, c.over)
		var le *cfb.LimitError
		if !errors.As(err, &le) || le.Limit != c.refused || !errors.Is(err, onearchive.ErrLimit) {
			t.Errorf("%s over the limit: %v", c.name, err)
		}
	}
}

func TestDamaged(t *testing.T) {
	l := build(3, sample())
	// Entry IDs, the root's children in name order: one, deep(er(leaf)),
	// mini, empty, large, larger.
	ids := map[string]int{}
	r, err := cfb.OpenBytes(l.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range r.Root().All() {
		ids[e.Name] = int(e.ID)
	}
	large, _ := r.Root().Child("large")
	one, _ := r.Root().Child("one")
	mini, _ := r.Root().Child("mini")
	top := int(r.Root().ChildID)

	put32 := func(off int, v uint32) func([]byte) {
		return func(b []byte) { binary.LittleEndian.PutUint32(b[off:], v) }
	}
	put16 := func(off int, v uint16) func([]byte) {
		return func(b []byte) { binary.LittleEndian.PutUint16(b[off:], v) }
	}
	fat := func(s uint32) int { return l.fat + 4*int(s) }
	for name, damage := range map[string]func([]byte){
		"signature":            put32(0, 0),
		"major version":        put16(26, 5),
		"byte order":           put16(28, 0xFEFF),
		"sector shift":         put16(30, 12),
		"huge sector shift":    put16(30, 0xFFFF),
		"mini sector shift":    put16(32, 7),
		"cutoff":               put32(56, 0),
		"huge FAT count":       put32(44, 0xFFFFFFFF),
		"FAT count":            put32(44, 2),
		"huge DIFAT count":     put32(72, 0xFFFFFFFF),
		"DIFAT start":          put32(68, 0),
		"huge mini FAT count":  put32(64, 0xFFFFFFFF),
		"mini FAT count":       put32(64, 0),
		"FAT sector past end":  put32(76, 1<<20),
		"directory past end":   put32(48, 1<<20),
		"no directory":         put32(48, endOfChain),
		"chain self loop":      put32(fat(large.StartSector), large.StartSector),
		"chain into free":      put32(fat(large.StartSector), free),
		"chain ends early":     put32(fat(large.StartSector), endOfChain),
		"mini chain loop":      put32(l.miniFAT+4*int(mini.StartSector), mini.StartSector),
		"mini chain past":      put32(l.dirField(ids["one"], 116), 1<<20),
		"shared mini sector":   put32(l.dirField(ids["one"], 116), mini.StartSector),
		"shared sector":        put32(l.dirField(ids["larger"], 116), large.StartSector),
		"size past chain":      put32(l.dirField(ids["large"], 120), 1<<20),
		"root type":            put16(l.dirField(0, 66), 0x0101),
		"object type":          put16(l.dirField(int(one.ID), 66), 0x0103),
		"color":                put16(l.dirField(int(one.ID), 66), 0x0202),
		"name length":          put16(l.dirField(int(one.ID), 64), 7),
		"huge name length":     put16(l.dirField(int(one.ID), 64), 0xFFFE),
		"empty name":           put16(l.dirField(int(one.ID), 64), 2),
		"unterminated name":    put16(l.dirField(int(one.ID), 6), 'x'),
		"sibling loop":         put32(l.dirField(top, 68), uint32(top)),
		"sibling is root":      put32(l.dirField(top, 68), 0),
		"sibling past end":     put32(l.dirField(top, 68), 1000),
		"sibling unused":       put32(l.dirField(top, 68), 11),
		"child of a stream":    put32(l.dirField(int(one.ID), 76), uint32(ids["leaf"])),
		"child is an ancestor": put32(l.dirField(ids["er"], 76), uint32(ids["deep"])),
		"duplicate name":       func(b []byte) { copy(b[l.dirField(ids["mini"], 0):][:66], b[l.dirField(ids["deep"], 0):]) },
		"siblings out of order": func(b []byte) {
			copy(b[l.dirField(ids["larger"], 0):], []byte{'a', 0, 0, 0})
			b[l.dirField(ids["larger"], 64)] = 4
		},
	} {
		b := bytes.Clone(l.file)
		damage(b)
		if _, err := cfb.OpenBytes(b); !errors.Is(err, cfb.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every prefix of a file is refused without a panic, the last sector's
// included.
func TestTruncated(t *testing.T) {
	file := build(3, message()).file
	for n := 0; n < len(file); n += 37 {
		_, err := cfb.OpenBytes(file[:n])
		if !errors.Is(err, cfb.ErrFormat) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
	// A size that overstates the input is a truncation too.
	_, err := cfb.NewReader(bytes.NewReader(file[:1024]), 1<<50)
	if !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, cfb.ErrFormat) {
		t.Fatal(err)
	}
}

func TestConcurrentReads(t *testing.T) {
	tree := sample()
	r, err := cfb.OpenBytes(build(4, tree).file)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := tree.kids[i%5]
			s, err := r.Root().OpenStream(k.name)
			if err != nil {
				t.Error(err)
				return
			}
			got, err := io.ReadAll(s)
			if err != nil || !bytes.Equal(got, k.data) {
				t.Error(k.name, "differs", err)
			}
		}()
	}
	wg.Wait()
}

type closeCounter struct {
	*bytes.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestClose(t *testing.T) {
	file := build(3, sample()).file
	in := &closeCounter{Reader: bytes.NewReader(file)}
	r, err := cfb.NewReader(in, int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || in.closed != 0 {
		t.Error("Close closed the caller's input", err)
	}

	path := filepath.Join(t.TempDir(), "a.cfb")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = cfb.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Root().OpenStream("large")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(s); !errors.Is(err, fs.ErrClosed) {
		t.Error("read after Close:", err)
	}
	if _, err := cfb.OpenFile(path + ".missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
}

func TestContextAndProbe(t *testing.T) {
	file := build(3, sample()).file
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cfb.NewReaderContext(ctx, bytes.NewReader(file), int64(len(file))); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if !cfb.Probe(bytes.NewReader(file), int64(len(file))) || cfb.Probe(bytes.NewReader(file), 7) ||
		cfb.Probe(strings.NewReader("PK\x03\x04data"), 8) {
		t.Error("Probe is wrong")
	}
}

func FuzzReader(f *testing.F) {
	for _, major := range []int{3, 4} {
		for _, tree := range []*node{storage(""), sample(), message()} {
			f.Add(build(major, tree).file)
		}
	}
	// Damaged files, so that recovery starts from its own paths.
	l := build(3, sample())
	f.Add(l.file[:len(l.file)-700])
	for _, off := range []int{26, 48, 76, l.dirField(1, 76), l.fat} {
		b := bytes.Clone(l.file)
		binary.LittleEndian.PutUint32(b[off:], 0x7777)
		f.Add(b)
	}
	// A storage and a stream that no link leads to.
	u := build(3, loose())
	binary.LittleEndian.PutUint32(u.file[u.dirField(2, 68):], noStream)
	binary.LittleEndian.PutUint32(u.file[u.dirField(2, 72):], noStream)
	f.Add(u.file)
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzRead(t, b)
		fuzzRead(t, b, cfb.WithRecovery())
	})
}

func fuzzRead(t *testing.T, b []byte, extra ...cfb.ReaderOption) {
	r, err := cfb.OpenBytes(b, append(extra, cfb.WithLimits(cfb.Limits{MaxEntries: 1000, MaxTotalSize: 1 << 22}),
		cfb.WithMaxDirectoryEntries(4096))...)
	if err != nil {
		if !errors.Is(err, cfb.ErrFormat) && !errors.Is(err, cfb.ErrLimit) {
			t.Fatal(err)
		}
		return
	}
	for _, e := range r.Unreachable() {
		if got, err := e.Append(nil); err == nil && int64(len(got)) != e.Size && e.Type == cfb.TypeStream {
			t.Fatal(e.Name, len(got), e.Size)
		}
	}
	var sum int64
	for _, e := range r.Root().All() {
		sum += e.Size
	}
	if sum > int64(len(b)) {
		t.Fatalf("%d bytes of streams from %d of file", sum, len(b))
	}
	if len(r.Damage()) > 0 {
		// Recovered names may repeat or be ones a Writer refuses.
		for _, e := range r.Root().All() {
			if got, err := e.Append(nil); err != nil || int64(len(got)) != e.Size {
				t.Fatalf("%q: %d of %d bytes: %v", e.Name, len(got), e.Size, err)
			}
		}
		return
	}
	// What can be read can be written again, and reads back the same.
	var out bytes.Buffer
	w := cfb.NewWriter(&out, cfb.WithLenientNames())
	if err := w.Root().CopyFrom(r.Root()); err != nil {
		t.Fatal("copy:", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal("write:", err)
	}
	again, err := cfb.OpenBytes(out.Bytes())
	if err != nil {
		t.Fatal("reopen:", err)
	}
	next, stop := iter.Pull2(again.Root().All())
	defer stop()
	for path, e := range r.Root().All() {
		got, err := e.Append(nil)
		if err != nil || int64(len(got)) != e.Size {
			t.Fatalf("%q: %d of %d bytes: %v", e.Name, len(got), e.Size, err)
		}
		path2, e2, ok := next()
		if !ok || path2 != path || e2.Type != e.Type {
			t.Fatalf("%q: copied as %q", path, path2)
		}
		if got2, err := e2.Append(nil); err != nil || !bytes.Equal(got, got2) {
			t.Fatalf("%q: copied content differs: %v", path, err)
		}
	}
	if _, _, ok := next(); ok {
		t.Fatal("the copy has more entries")
	}
}
