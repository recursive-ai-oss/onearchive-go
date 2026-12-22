package zip_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

var stamp = time.Date(2024, 3, 4, 12, 30, 10, 0, time.UTC)

type written struct {
	name   string
	method zip.Method
	data   []byte
}

var contents = []written{
	{"mimetype", zip.Store, []byte("application/example")},
	{"word/", zip.Deflate, nil},
	{"word/document.xml", zip.Deflate, pattern(300000)},
	{"word/empty", zip.Deflate, nil},
	{"word/naïve.bin", zip.Store, pattern(70000)},
}

// write writes contents with Add, or with Create in small pieces.
func write(t testing.TB, w io.Writer, create, declare bool, opts ...zip.WriterOption) {
	t.Helper()
	z := zip.NewWriter(w, opts...)
	for _, c := range contents {
		h := &zip.Header{Name: c.name, Method: c.method, Modified: stamp}
		before := *h
		if !create {
			if err := z.Add(h, c.data); err != nil {
				t.Fatal(c.name, err)
			}
		} else {
			if declare {
				h.Size, before.Size = int64(len(c.data)), int64(len(c.data))
			}
			dst, err := z.Create(h)
			if err != nil {
				t.Fatal(c.name, err)
			}
			for rest := c.data; len(rest) > 0; {
				n := min(len(rest), 7001)
				if _, err := dst.Write(rest[:n]); err != nil {
					t.Fatal(c.name, err)
				}
				rest = rest[n:]
			}
			if err := dst.Close(); err != nil {
				t.Fatal(c.name, err)
			}
		}
		if h.Name != before.Name || h.Flags != 0 || h.CRC32 != 0 || h.Size != before.Size || h.Extra != nil {
			t.Fatal("the header was changed")
		}
	}
	if err := z.SetComment("made here"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal("second Close:", err)
	}
}

// verify reads an archive both ways and compares it with contents.
func verify(t testing.TB, b []byte) {
	t.Helper()
	r := open(t, b)
	if r.Comment() != "made here" {
		t.Error("comment", r.Comment())
	}
	list := entries(t, r)
	if len(list) != len(contents) {
		t.Fatal(len(list), "entries")
	}
	for i, e := range list {
		c := contents[i]
		if e.Name != c.name || !e.Modified.Equal(stamp) || e.ReaderVersion == 0 {
			t.Error(c.name, e.Name, e.Modified, e.ReaderVersion)
		}
		if want := c.method; len(c.data) > 0 && e.Method != want || len(c.data) == 0 && e.Method != zip.Store && e.CompressedSize != 0 {
			t.Error(c.name, "method", e.Method)
		}
		if err := checkEntry(e, c.data); err != nil {
			t.Error(err)
		}
	}
	s := zip.NewStreamReader(bytes.NewReader(b))
	for _, c := range contents {
		h, err := s.Next()
		if err != nil {
			t.Fatal("forward", c.name, err)
		}
		got, err := io.ReadAll(s)
		// A stored entry of undeclared length behind a descriptor has no end
		// that a forward reader can find.
		if errors.Is(err, zip.ErrUnsupported) && c.method == zip.Store && h.Flags&zip.FlagDataDescriptor != 0 {
			return
		}
		if err != nil || !bytes.Equal(got, c.data) {
			t.Fatal("forward", c.name, err)
		}
	}
	if _, err := s.Next(); err != io.EOF {
		t.Fatal(err)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	for _, mode := range []zip.Zip64Mode{zip.Zip64Auto, zip.Zip64Always, zip.Zip64Never} {
		for _, create := range []bool{false, true} {
			for _, declare := range []bool{false, true} {
				var stream, file bytes.Buffer
				write(t, &stream, create, declare, zip.WithZip64(mode))
				verify(t, stream.Bytes())

				f, err := os.Create(filepath.Join(t.TempDir(), "a.zip"))
				if err != nil {
					t.Fatal(err)
				}
				// Offsets count from where the Writer began.
				f.WriteString("stub")
				write(t, f, create, declare, zip.WithZip64(mode))
				f.Close()
				patched, err := os.ReadFile(f.Name())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := zip.OpenBytes(patched); err != nil {
					t.Fatal("behind a stub:", err)
				}
				patched = patched[4:]
				verify(t, patched)
				for _, e := range entries(t, open(t, patched)) {
					if e.Flags&zip.FlagDataDescriptor != 0 {
						t.Error(e.Name, "descriptor on output that can seek")
					}
				}

				// DescriptorAlways gives the same bytes on every output.
				write(t, &file, create, declare, zip.WithZip64(mode), zip.WithDataDescriptors(zip.DescriptorAlways))
				if !bytes.Equal(file.Bytes(), stream.Bytes()) {
					t.Error("DescriptorAlways differs from a stream")
				}
			}
		}
	}
}

func TestWriteDeterministic(t *testing.T) {
	var first []byte
	for _, procs := range []int{1, 4} {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
		for range 2 {
			var b bytes.Buffer
			write(t, &b, false, false)
			if first == nil {
				first = b.Bytes()
			} else if !bytes.Equal(first, b.Bytes()) {
				t.Fatal("the output changed")
			}
		}
	}
}

// A ZIP64 local header that a descriptor follows holds zeros, never
// 0xFFFFFFFF.
func TestZip64Descriptor(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b, zip.WithZip64(zip.Zip64Always))
	dst, err := z.Create(&zip.Header{Name: "a", Method: zip.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(dst, "content")
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	h := b.Bytes()
	if le := binary.LittleEndian; le.Uint16(h[4:]) != 45 || le.Uint32(h[18:]) != 0 || le.Uint32(h[22:]) != 0 ||
		le.Uint16(h[31:]) != 1 || !bytes.Equal(h[35:51], make([]byte, 16)) {
		t.Errorf("local header % x", h[:51])
	}
}

// A failed entry leaves no archive that reads as whole.
func TestWriteFailures(t *testing.T) {
	for _, c := range []struct {
		declared int64
		write    string
	}{{3, "longer"}, {20, "short"}} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		dst, _ := z.Create(&zip.Header{Name: "a", Method: zip.Deflate, Size: c.declared})
		_, werr := io.WriteString(dst, c.write)
		if err := z.Close(); err == nil {
			t.Error("closed after a wrong size", werr)
		}
		if err := z.Add(&zip.Header{Name: "b"}, nil); err == nil || bytes.Contains(b.Bytes(), []byte("PK\x05\x06")) {
			t.Error("the writer went on")
		}
	}

	// What is refused before anything is written leaves the Writer usable.
	var b bytes.Buffer
	z := zip.NewWriter(&b, zip.WithLevel(13))
	for _, h := range []*zip.Header{
		nil,
		{},
		{Name: "a\x00b"},
		{Name: "a\xff"},
		{Name: "a", Method: zip.Deflate},
		{Name: "a", Method: zip.XZ},
		{Name: "a", Extra: []byte{1, 2, 3}},
		{Name: "a", CreatorVersion: 3 << 8, ExternalAttrs: 0o010644 << 16},
		{Name: string(make([]byte, 70000))},
	} {
		if err := z.Add(h, []byte("x")); err == nil {
			t.Errorf("%+.40v accepted", h)
		}
	}
	if err := z.Add(&zip.Header{Name: "d/"}, []byte("x")); err == nil {
		t.Error("content for a directory")
	}
	dir, err := z.Create(&zip.Header{Name: "d/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Write([]byte("x")); err == nil {
		t.Error("content for a directory")
	}
	if err := z.Close(); err != nil || len(entries(t, open(t, b.Bytes()))) != 1 {
		t.Fatal(err)
	}
	if _, err := dir.Write([]byte("x")); err == nil {
		t.Error("write after Close")
	}

	z = zip.NewWriter(io.Discard, zip.WithEncryption(zip.ZipCrypto, "secret"))
	if err := z.Add(&zip.Header{Name: "a"}, []byte("x")); !errors.Is(err, zip.ErrUnsupported) {
		t.Error("encryption:", err)
	}
	z = zip.NewWriter(io.Discard, zip.WithDataDescriptors(zip.DescriptorNever))
	if _, err := z.Create(&zip.Header{Name: "a"}); err == nil {
		t.Error("DescriptorNever on a stream")
	}

	z = zip.NewWriter(io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := z.AddContext(ctx, &zip.Header{Name: "a"}, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if err := z.Close(); !errors.Is(err, context.Canceled) {
		t.Error("a cancelled Writer closed:", err)
	}
}

// The output of AddContext with a context that can end is that of Add.
func TestAddContext(t *testing.T) {
	data := pattern(3 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var a, b bytes.Buffer
	for i, out := range []*bytes.Buffer{&a, &b} {
		z := zip.NewWriter(out)
		h := &zip.Header{Name: "big", Method: zip.Deflate}
		var err error
		if i == 0 {
			err = z.Add(h, data)
		} else {
			err = z.AddContext(ctx, h, data)
		}
		if err := errors.Join(err, z.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Error("AddContext differs from Add")
	}
}

// Copy changes no byte of an archive this package wrote from known sizes.
func TestCopy(t *testing.T) {
	var src bytes.Buffer
	write(t, &src, false, false)
	for _, lazy := range []bool{false, true} {
		opts := []zip.ReaderOption{}
		if lazy {
			opts = append(opts, zip.WithLazyDirectory())
		}
		r := open(t, src.Bytes(), opts...)
		var dst bytes.Buffer
		z := zip.NewWriter(&dst)
		for _, e := range entries(t, r) {
			if err := z.Copy(e); err != nil {
				t.Fatal(e.Name, err)
			}
		}
		z.SetComment(string(r.RawComment()))
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(src.Bytes(), dst.Bytes()) {
			t.Error("the copy differs")
		}
	}

	// Descriptors are dropped, and a rename is a nil RawName.
	var dst bytes.Buffer
	z := zip.NewWriter(&dst)
	for i, e := range entries(t, open(t, build("", sample...))) {
		if i == 4 {
			e.Name, e.RawName = "renamed", nil
		}
		if err := z.Copy(e); err != nil {
			t.Fatal(e.Name, err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	for i, e := range entries(t, open(t, dst.Bytes())) {
		if e.Flags&zip.FlagDataDescriptor != 0 || i == 4 && e.Name != "renamed" {
			t.Error(e.Name, e.Flags)
		}
		if err := checkEntry(e, sample[i].data); err != nil {
			t.Error(err)
		}
	}
	if err := zip.NewWriter(io.Discard).Copy(&zip.Entry{}); !errors.Is(err, fs.ErrInvalid) {
		t.Error(err)
	}
}

func TestHeaderTimes(t *testing.T) {
	for _, c := range []struct {
		in   time.Time
		want time.Time
	}{
		{time.Time{}, time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)},
		{stamp, stamp},
		{stamp.Add(12345600), stamp.Add(12345600)},
		{time.Date(1960, 1, 1, 0, 0, 1, 0, time.UTC), time.Date(1960, 1, 1, 0, 0, 1, 0, time.UTC)},
		{time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		if err := errors.Join(z.Add(&zip.Header{Name: "a", Modified: c.in}, nil), z.Close()); err != nil {
			t.Fatal(err)
		}
		if got := entries(t, open(t, b.Bytes()))[0].Modified; !got.Equal(c.want) {
			t.Error(c.in, "came back as", got)
		}
	}
}

type closeCounter struct {
	bytes.Buffer
	closed bool
}

func (c *closeCounter) Close() error { c.closed = true; return nil }

// Close leaves the caller's output open.
func TestWriterLeavesOutputOpen(t *testing.T) {
	var out closeCounter
	if err := zip.NewWriter(&out).Close(); err != nil || out.closed {
		t.Error(err, out.closed)
	}
}
