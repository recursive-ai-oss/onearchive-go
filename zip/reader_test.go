package zip_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>9)
	}
	return b
}

var sample = []testEntry{
	{name: "dir/", attrs: 0o40755 << 16},
	{name: "dir/stored", data: pattern(100)},
	{name: "dir/deflated", data: pattern(200000), method: 8},
	{name: "empty", method: 8},
	{name: "described", data: pattern(5000), method: 8, descriptor: true},
	{name: "described-stored", data: pattern(50), descriptor: true},
	{name: "last", data: []byte("last")},
}

func entries(t testing.TB, r *zip.Reader) []*zip.Entry {
	t.Helper()
	var out []*zip.Entry
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func open(t testing.TB, b []byte, opts ...zip.ReaderOption) *zip.Reader {
	t.Helper()
	r, err := zip.OpenBytes(b, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkEntry(e *zip.Entry, want []byte) error {
	rc, err := e.Open()
	if err != nil {
		return err
	}
	got, err := io.ReadAll(iotest.HalfReader(rc))
	if err != nil {
		return err
	}
	if err := rc.Close(); err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New(e.Name + ": Open gave other content")
	}
	for _, room := range []int{0, len(want), len(want) + 100} {
		dst := append(make([]byte, 0, 3+room), "abc"...)
		got, err = e.Append(dst)
		if err != nil {
			return err
		}
		if string(got[:3]) != "abc" || !bytes.Equal(got[3:], want) {
			return errors.New(e.Name + ": Append gave other content")
		}
		if room >= len(want) && cap(dst) > 0 && &got[0] != &dst[0] {
			return errors.New(e.Name + ": Append reallocated a large enough buffer")
		}
	}
	return nil
}

func TestRead(t *testing.T) {
	data := build("a comment", sample...)
	for name, b := range map[string][]byte{"plain": data, "stub": append([]byte("#!stub\n"), data...)} {
		for _, lazy := range []bool{false, true} {
			opts := []zip.ReaderOption{}
			if lazy {
				opts = append(opts, zip.WithLazyDirectory())
			}
			// Through io.ReaderAt, so that the in-memory shortcuts are not all there is.
			fromReaderAt, err := zip.NewReader(bytes.NewReader(b), int64(len(b)), opts...)
			if err != nil {
				t.Fatal(name, lazy, err)
			}
			for _, r := range []*zip.Reader{fromReaderAt, open(t, b, opts...)} {
				if r.Comment() != "a comment" || string(r.RawComment()) != "a comment" {
					t.Errorf("comment %q", r.Comment())
				}
				list := entries(t, r)
				if len(list) != len(sample) {
					t.Fatalf("%d entries", len(list))
				}
				for i := len(list) - 1; i >= 0; i-- {
					e, want := list[i], sample[i]
					if e.Name != want.name || e.Size != int64(len(want.data)) {
						t.Errorf("entry %d is %q of %d bytes", i, e.Name, e.Size)
					}
					if err := checkEntry(e, want.data); err != nil {
						t.Error(name, lazy, err)
					}
					raw, err := e.OpenRaw()
					if err != nil {
						t.Fatal(err)
					}
					stored, err := io.ReadAll(raw)
					if err != nil || int64(len(stored)) != e.CompressedSize {
						t.Errorf("%s: %d raw bytes, %v", e.Name, len(stored), err)
					}
				}
			}
		}
	}
}

// reorder lists the directory records of build's output last first.
func reorder(b []byte) []byte {
	var starts []int
	end := bytes.LastIndex(b, []byte("PK\x05\x06"))
	for i := 0; i < end; i++ {
		if bytes.HasPrefix(b[i:], []byte("PK\x01\x02")) {
			starts = append(starts, i)
		}
	}
	out := bytes.Clone(b[:starts[0]])
	for i := len(starts) - 1; i >= 0; i-- {
		next := end
		if i+1 < len(starts) {
			next = starts[i+1]
		}
		out = append(out, b[starts[i]:next]...)
	}
	return append(out, b[end:]...)
}

func TestDirectoryOutOfOrder(t *testing.T) {
	b := reorder(build("", sample...))
	for _, r := range []*zip.Reader{open(t, b), open(t, b, zip.WithLazyDirectory())} {
		list := entries(t, r)
		for i, e := range list {
			want := sample[len(sample)-1-i]
			if e.Name != want.name {
				t.Fatalf("entry %d is %q", i, e.Name)
			}
			if err := checkEntry(e, want.data); err != nil {
				t.Error(err)
			}
		}
	}
}

// Two names for one local header must be refused, in order or not.
func TestOverlap(t *testing.T) {
	b := build("", testEntry{name: "a", data: pattern(10)}, testEntry{name: "b", data: pattern(10)})
	second := bytes.LastIndex(b, []byte("PK\x01\x02"))
	copy(b[second+42:], []byte{0, 0, 0, 0})
	for _, b := range [][]byte{b, reorder(b)} {
		for _, opts := range [][]zip.ReaderOption{nil, {zip.WithLazyDirectory()}} {
			if _, err := zip.OpenBytes(b, opts...); !errors.Is(err, zip.ErrFormat) {
				t.Errorf("got %v", err)
			}
		}
	}
}

// Entries too large for one-shot decoding are streamed, so that a context can
// stop them.
func TestLargeEntry(t *testing.T) {
	data := pattern(17 << 20)
	r := open(t, build("", testEntry{name: "big", data: data, method: 8}))
	e := entries(t, r)[0]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, dst := range [][]byte{nil, make([]byte, 0, len(data))} {
		got, err := e.AppendContext(ctx, dst)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(len(got), err)
		}
	}
	rc, err := e.OpenContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(rc); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	rc.Close()
	if _, err := rc.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Error("read after Close:", err)
	}
	if got, err := e.AppendContext(ctx, []byte("x")); !errors.Is(err, context.Canceled) || string(got) != "x" {
		t.Error(err)
	}
}

func TestConcurrentReads(t *testing.T) {
	b := build("", sample...)
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)), zip.WithLazyDirectory())
	if err != nil {
		t.Fatal(err)
	}
	list := entries(t, r)
	var wg sync.WaitGroup
	for range 4 {
		for i, e := range list {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := checkEntry(e, sample[i].data); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
}

func TestLimits(t *testing.T) {
	three := build("",
		testEntry{name: "a/b/c", data: pattern(100)},
		testEntry{name: "name-of-20-bytes-xxx", data: pattern(200), method: 8},
		testEntry{name: "c", data: pattern(300)})
	link := build("", testEntry{name: "l", data: pattern(300), attrs: 0o120777 << 16})
	for _, c := range []struct {
		limit string
		input []byte
		at    zip.Limits // just enough
		under zip.Limits // one short
	}{
		{"MaxEntries", three, zip.Limits{MaxEntries: 3}, zip.Limits{MaxEntries: 2}},
		{"MaxEntrySize", three, zip.Limits{MaxEntrySize: 300}, zip.Limits{MaxEntrySize: 299}},
		{"MaxTotalSize", three, zip.Limits{MaxTotalSize: 600}, zip.Limits{MaxTotalSize: 599}},
		{"MaxNameLength", three, zip.Limits{MaxNameLength: 20}, zip.Limits{MaxNameLength: 19}},
		{"MaxNameDepth", three, zip.Limits{MaxNameDepth: 3}, zip.Limits{MaxNameDepth: 2}},
		{"MaxNameLength", link, zip.Limits{MaxNameLength: 300}, zip.Limits{MaxNameLength: 299}},
	} {
		for _, opts := range [][]zip.ReaderOption{nil, {zip.WithLazyDirectory()}} {
			if _, err := zip.OpenBytes(c.input, append(opts, zip.WithLimits(c.at))...); err != nil {
				t.Errorf("%s at the limit: %v", c.limit, err)
			}
			_, err := zip.OpenBytes(c.input, append(opts, zip.WithLimits(c.under))...)
			var le *zip.LimitError
			if !errors.As(err, &le) || le.Limit != c.limit {
				t.Errorf("%s over the limit: %v", c.limit, err)
			}
		}
	}

	// The directory is 3 records of 46 bytes and names of 5, 20 and 1.
	if _, err := zip.OpenBytes(three, zip.WithMaxDirectorySize(164)); err != nil {
		t.Error(err)
	}
	if _, err := zip.OpenBytes(three, zip.WithMaxDirectorySize(163)); !errors.Is(err, zip.ErrLimit) {
		t.Error("MaxDirectorySize:", err)
	}
	if _, err := zip.OpenBytes(three, zip.WithMaxDirectorySize(163), zip.WithLazyDirectory()); err != nil {
		t.Error("lazy:", err)
	}

	// Raw bytes count too.
	r := open(t, build("", testEntry{name: "a", data: pattern(100), method: 8}), zip.WithLimits(zip.Limits{MaxTotalSize: 104}))
	if _, err := entries(t, r)[0].OpenRaw(); !errors.Is(err, zip.ErrLimit) {
		t.Error("raw:", err)
	}
}

// The ratio is judged from the declared sizes, before anything is decoded.
func TestExpansionRatio(t *testing.T) {
	size := uint32(64 << 20)
	b := build("", testEntry{name: "bomb", data: pattern(100), method: 8, size: &size})
	e := entries(t, open(t, b))[0]
	var le *zip.LimitError
	if _, err := e.Open(); !errors.As(err, &le) || le.Limit != "MaxExpansionRatio" {
		t.Error(err)
	}
	if _, err := e.Append(nil); !errors.As(err, &le) {
		t.Error(err)
	}
	e = entries(t, open(t, b, zip.WithLimits(zip.Limits{MaxExpansionRatio: zip.Unlimited})))[0]
	if got, err := e.Append(nil); !errors.Is(err, zip.ErrFormat) || got != nil {
		t.Error("lying size:", err)
	}
}

func TestWrongSizes(t *testing.T) {
	for _, method := range []uint16{0, 8} {
		for _, size := range []uint32{0, 99, 101} {
			b := build("", testEntry{name: "a", data: pattern(100), method: method, size: &size})
			e := entries(t, open(t, b))[0]
			if _, err := e.Append(nil); !errors.Is(err, zip.ErrFormat) {
				t.Errorf("method %d size %d: Append: %v", method, size, err)
			}
			rc, err := e.Open()
			if err == nil {
				var got []byte
				got, err = io.ReadAll(rc)
				if len(got) > int(size) {
					t.Errorf("method %d size %d: Open gave %d bytes", method, size, len(got))
				}
			}
			if !errors.Is(err, zip.ErrFormat) {
				t.Errorf("method %d size %d: Open: %v", method, size, err)
			}
		}
	}
}

func TestChecksum(t *testing.T) {
	for _, method := range []uint16{0, 8} {
		b := build("", testEntry{name: "a", data: []byte("checked content"), method: method})
		b[bytes.Index(b, []byte("checked"))] = 'C'
		e := entries(t, open(t, b))[0]
		if _, err := e.Append(nil); !errors.Is(err, zip.ErrChecksum) {
			t.Error(err)
		}
		rc, _ := e.Open()
		if _, err := io.ReadAll(rc); !errors.Is(err, zip.ErrChecksum) {
			t.Error(err)
		}
		e = entries(t, open(t, b, zip.WithoutChecksum()))[0]
		if _, err := e.Append(nil); err != nil {
			t.Error(err)
		}
	}
}

func TestUnsupported(t *testing.T) {
	for _, c := range []struct {
		e    testEntry
		want string
	}{
		{testEntry{name: "a", data: pattern(20), method: 97}, "compression method method 97"},
		{testEntry{name: "a", data: pattern(20), method: 6}, "compression method method 6"},
		{testEntry{name: "a", data: pattern(20), flags: 1 | zip.FlagStrong}, "strong encryption"},
	} {
		e := entries(t, open(t, build("", c.e)))[0]
		var ue *zip.UnsupportedError
		if _, err := e.Open(); !errors.As(err, &ue) || ue.Feature != c.want {
			t.Error(err)
		}
		if _, err := e.OpenRaw(); err != nil {
			t.Error("raw:", err)
		}
	}
}

type closeRecorder struct {
	*bytes.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

// Close leaves the caller's input alone and releases what OpenFile opened.
func TestClose(t *testing.T) {
	b := build("", sample...)
	src := &closeRecorder{Reader: bytes.NewReader(b)}
	r, err := zip.NewReader(src, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || src.closed {
		t.Error("Close closed the caller's input", err)
	}

	path := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = zip.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e := entries(t, r)[1]
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Append(nil); !errors.Is(err, os.ErrClosed) {
		t.Error("read after Close:", err)
	}
}

func TestProbe(t *testing.T) {
	b := build("", sample...)
	for _, c := range []struct {
		in   []byte
		want bool
	}{
		{b, true}, {build(""), true}, {b[:40], true}, {nil, false}, {[]byte("PK"), false}, {pattern(100000), false},
	} {
		if got := zip.Probe(bytes.NewReader(c.in), int64(len(c.in))); got != c.want {
			t.Errorf("%d bytes: %v", len(c.in), got)
		}
	}
}

func TestModeAndTimes(t *testing.T) {
	for _, mode := range []fs.FileMode{0o644, fs.ModeDir | 0o755, fs.ModeSymlink | 0o777, fs.ModeSetuid | fs.ModeSticky | 0o700,
		fs.ModeDevice | 0o600, fs.ModeDevice | fs.ModeCharDevice, fs.ModeNamedPipe, fs.ModeSocket} {
		var h zip.Header
		h.SetMode(mode)
		if got := h.Mode(); got != mode {
			t.Errorf("%v came back as %v", mode, got)
		}
	}
	e := entries(t, open(t, build("", testEntry{name: "a"})))[0]
	if want := time.Date(2024, 3, 4, 12, 0, 0, 0, time.UTC); !e.Modified.Equal(want) {
		t.Error(e.Modified)
	}
	long := strings.Repeat("n", 4097)
	if _, err := zip.OpenBytes(build("", testEntry{name: long})); !errors.Is(err, zip.ErrLimit) {
		t.Error(err)
	}
}
