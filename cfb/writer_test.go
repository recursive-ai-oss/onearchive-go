package cfb_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"recursiveai.org/go/onearchive/cfb"
)

// add puts what n holds into s.
func add(t *testing.T, s *cfb.StorageWriter, n *node, reverse bool) {
	t.Helper()
	kids := slices.Clone(n.kids)
	if reverse {
		slices.Reverse(kids)
	}
	for i, k := range kids {
		var err error
		switch {
		case !k.stream:
			var sub *cfb.StorageWriter
			sub, err = s.CreateStorage(k.name, cfb.Metadata{CLSID: k.clsid, ModifiedFileTime: k.modified})
			if err == nil {
				add(t, sub, k, reverse)
			}
		case i%3 == 0:
			err = s.Add(k.name, k.data)
		case i%3 == 1:
			err = s.AddReader(k.name, iotest.HalfReader(bytes.NewReader(k.data)))
		default:
			err = s.AddReaderAt(k.name, bytes.NewReader(k.data), int64(len(k.data)))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func written(t *testing.T, fill func(*cfb.Writer), opts ...cfb.WriterOption) []byte {
	t.Helper()
	var out bytes.Buffer
	w := cfb.NewWriter(&out, opts...)
	fill(w)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(t *testing.T, b []byte) *cfb.Reader {
	t.Helper()
	r, err := cfb.OpenBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWrite(t *testing.T) {
	many := storage("")
	for i := range 700 {
		many.kids = append(many.kids, stream(fmt.Sprint("s", i), pattern(i*11, byte(i))))
	}
	for _, version := range []int{3, 4} {
		for _, tree := range []*node{storage(""), sample(), message(), many,
			storage("", stream("big", pattern(8<<20, 9)), stream("x", nil))} {
			var first []byte
			for _, reverse := range []bool{false, true} {
				b := written(t, func(w *cfb.Writer) { add(t, w.Root(), tree, reverse) }, cfb.WithVersion(version))
				if first == nil {
					first = b
				} else if !bytes.Equal(first, b) {
					t.Fatal("output differs")
				}
				r := open(t, b)
				if got := r.Header().MajorVersion; got != uint16(version) {
					t.Fatal("version", got)
				}
				check(t, r.Root(), tree)
			}
		}
	}
}

// The same entries give the same bytes whatever order they arrive in.
func TestWriteDeterministic(t *testing.T) {
	names := []string{"b", "a", "cc", "Δ", "dir"}
	make := func(names []string) []byte {
		return written(t, func(w *cfb.Writer) {
			for _, n := range names {
				s, err := w.Root().At("in", "side")
				if err == nil {
					err = s.Add(n, []byte(n))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	first := make(names)
	slices.Reverse(names)
	if !bytes.Equal(first, make(names)) {
		t.Fatal("output depends on the order")
	}
}

func TestWriteRefused(t *testing.T) {
	var out bytes.Buffer
	w := cfb.NewWriter(&out, cfb.WithMaxBufferedSize(10), cfb.WithWriterMaxDirectoryEntries(5))
	root := w.Root()
	if err := root.Add("Stream", []byte("123456")); err != nil {
		t.Fatal(err)
	}
	pending, err := root.At("a", "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		err  error
		want error
	}{
		{"empty", pending.Add("", nil), fs.ErrInvalid},
		{"long", pending.Add(strings.Repeat("x", 32), nil), fs.ErrInvalid},
		{"surrogates", pending.Add(strings.Repeat("😀", 16), nil), fs.ErrInvalid},
		{"null", pending.Add("a\x00", nil), fs.ErrInvalid},
		{"slash", pending.Add("a/b", nil), fs.ErrInvalid},
		{"not UTF-8", pending.Add("\xff", nil), fs.ErrInvalid},
		{"duplicate", root.Add("STREAM", nil), fs.ErrExist},
		{"buffered", pending.Add("s", []byte("12345")), cfb.ErrLimit},
		{"buffered reader", pending.AddReader("s", strings.NewReader("12345")), cfb.ErrLimit},
		{"reader error", pending.AddReader("s", iotest.ErrReader(io.ErrClosedPipe)), io.ErrClosedPipe},
		{"negative size", pending.AddReaderAt("s", nil, -1), fs.ErrInvalid},
		{"over 2 GiB", pending.AddReaderAt("s", nil, 1<<31+1), cfb.ErrUnsupported},
		{"early time", pending.SetMetadata(cfb.Metadata{Modified: time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)}), fs.ErrInvalid},
		{"root creation", root.SetMetadata(cfb.Metadata{CreatedFileTime: 1}), fs.ErrInvalid},
		{"copy stream", pending.CopyFrom(mustChild(t, open(t, build(3, sample()).file).Root(), "one")), fs.ErrInvalid},
		{"directory limit", pending.CopyFrom(open(t, build(3, sample()).file).Root()), cfb.ErrLimit},
	} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, c.err, c.want)
		}
	}
	if _, err := root.At("stream"); !errors.Is(err, fs.ErrExist) {
		t.Error("At through a stream:", err)
	}
	if _, err := root.CreateStorage("stream", cfb.Metadata{}); !errors.Is(err, fs.ErrExist) {
		t.Error("storage over a stream:", err)
	}
	// A storage that is only a parent can be created once.
	if err := pending.Add("leaf", []byte("1234")); err != nil {
		t.Fatal(err)
	}
	if _, err := root.CreateStorage("A", cfb.Metadata{StateBits: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := root.CreateStorage("a", cfb.Metadata{}); !errors.Is(err, fs.ErrExist) {
		t.Error("created twice:", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := root.Add("late", nil); !errors.Is(err, fs.ErrClosed) {
		t.Error("add after Close:", err)
	}
	n := out.Len()
	if err := w.Close(); err != nil || out.Len() != n {
		t.Error("second Close wrote:", err)
	}
	var paths []string
	for p := range open(t, out.Bytes()).Root().All() {
		paths = append(paths, p)
	}
	if want := []string{"a", "a/b", "a/b/leaf", "Stream"}; !slices.Equal(paths, want) {
		t.Errorf("paths %q, want %q", paths, want)
	}
}

func mustChild(t *testing.T, e *cfb.Entry, name string) *cfb.Entry {
	t.Helper()
	c, ok := e.Child(name)
	if !ok {
		t.Fatal("no", name)
	}
	return c
}

func TestCopy(t *testing.T) {
	src := written(t, func(w *cfb.Writer) {
		m := cfb.Metadata{CLSID: cfb.CLSID{1}, StateBits: 3, CreatedFileTime: 1<<64 - 1, ModifiedFileTime: 5}
		s, err := w.Root().CreateStorage("m", m)
		if err != nil {
			t.Fatal(err)
		}
		add(t, s, message(), false)
	}, cfb.WithVersion(4))
	in := open(t, src)
	from := mustChild(t, in.Root(), "m")

	// A storage into the root, which records no creation time, and into a
	// nested storage.
	b := written(t, func(w *cfb.Writer) {
		if err := w.Root().CopyFrom(from); err != nil {
			t.Fatal(err)
		}
		if err := w.Root().CopyFrom(from); !errors.Is(err, fs.ErrExist) {
			t.Fatal("copied twice:", err)
		}
		deep, err := w.Root().At("x", "y")
		if err == nil {
			err = deep.CopyFrom(in.Root())
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	out := open(t, b)
	root := out.Root()
	if root.CLSID != from.CLSID || root.StateBits != 3 || root.CreatedFileTime != 0 || root.ModifiedFileTime != 5 {
		t.Error("root metadata", root.Metadata())
	}
	y, err := root.Lookup("x/y/m")
	if err != nil {
		t.Fatal(err)
	}
	if y.Metadata() != from.Metadata() {
		t.Error("metadata", y.Metadata(), from.Metadata())
	}
	check(t, y, message())
}

func TestCopyNames(t *testing.T) {
	for _, name := range []string{"a!b", "a:b", "a\\b"} {
		from := open(t, build(3, storage("", stream(name, []byte("x")))).file).Root()
		err := cfb.NewWriter(io.Discard).Root().CopyFrom(from)
		if !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: %v", name, err)
		}
		b := written(t, func(w *cfb.Writer) {
			if err := w.Root().CopyFrom(from); err != nil {
				t.Fatal(err)
			}
		}, cfb.WithLenientNames())
		mustChild(t, open(t, b).Root(), name)
	}
}

func TestNames(t *testing.T) {
	lone := []uint16{'a', 0xD800, 'b', 0xD83D, 0xDE00, 0xDFFF}
	s := cfb.NameFromUTF16(lone)
	b := written(t, func(w *cfb.Writer) {
		if err := w.Root().Add(s, nil); err != nil {
			t.Fatal(err)
		}
	})
	e := mustChild(t, open(t, b).Root(), s)
	if !slices.Equal(e.RawName, lone) {
		t.Fatalf("%x", e.RawName)
	}
	for _, path := range []string{e.SafeName(), "/" + e.SafeName() + "/"} {
		if got, err := cfb.ParsePath(path); err != nil || !slices.Equal(got, []string{s}) {
			t.Errorf("%q: %q %v", path, got, err)
		}
	}
	got, err := cfb.ParsePath("100%/%00/%zzzz/%002f/%0041x/%002E%002E")
	if want := []string{"100%", "%00", "%zzzz", "%002f", "Ax", ".."}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%q %v", got, err)
	}
	for _, path := range []string{"a/./b", "..", "\xff"} {
		if _, err := cfb.ParsePath(path); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: %v", path, err)
		}
	}
}

func TestWriteFails(t *testing.T) {
	if err := cfb.NewWriter(io.Discard, cfb.WithVersion(5)).Close(); !errors.Is(err, fs.ErrInvalid) {
		t.Error("version 5:", err)
	}

	// A source shorter than it was said to be.
	w := cfb.NewWriter(io.Discard)
	if err := w.Root().AddReaderAt("s", strings.NewReader("abc"), 5000); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("short source:", err)
	}
	if err := w.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("second Close:", err)
	}

	pr, pw := io.Pipe()
	pr.Close()
	cw := cfb.NewWriter(pw)
	if err := cw.Close(); !errors.Is(err, io.ErrClosedPipe) {
		t.Error("output error:", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := cfb.NewWriter(&out).CloseContext(ctx); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Error("cancelled:", err)
	}
}

type closeSpy struct {
	bytes.Buffer
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestWriterDoesNotClose(t *testing.T) {
	var out closeSpy
	if err := cfb.NewWriter(&out).Close(); err != nil || out.closed || out.Len() != 3*512 {
		t.Error(err, out.closed, out.Len())
	}
}

func ExampleWriter() {
	var file bytes.Buffer
	w := cfb.NewWriter(&file)
	root := w.Root()
	if err := root.Add("\x05SummaryInformation", []byte("properties")); err != nil {
		log.Fatal(err)
	}
	attach, err := root.CreateStorage("__attach_version1.0_#00000000", cfb.Metadata{
		Modified: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := attach.AddReader("body", strings.NewReader("Hello")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	r, err := cfb.OpenBytes(file.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	for path, e := range r.Root().All() {
		fmt.Println(path, e.Type, e.Size)
	}
	// Output:
	// %0005SummaryInformation stream 10
	// __attach_version1.0_#00000000 storage 0
	// __attach_version1.0_#00000000/body stream 5
}

// The message attached to another becomes a file of its own.
func ExampleStorageWriter_CopyFrom() {
	r, err := cfb.OpenBytes(build(3, message()).file)
	if err != nil {
		log.Fatal(err)
	}
	attached, err := r.Root().Lookup("__attach_version1.0_#00000000/__substg1.0_3701000D")
	if err != nil {
		log.Fatal(err)
	}
	var file bytes.Buffer
	w := cfb.NewWriter(&file)
	if err := w.Root().CopyFrom(attached); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil { // reads the content from r
		log.Fatal(err)
	}
	out, err := cfb.OpenBytes(file.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	for path := range out.Root().All() {
		fmt.Println(path)
	}
	// Output:
	// body
	// __substg1.0_0037001F
}

func ExampleStorageWriter_At() {
	var file bytes.Buffer
	w := cfb.NewWriter(&file, cfb.WithVersion(4))
	// The storages on the way are made when the stream is.
	s, err := w.Root().At("ObjectPool", "_1234")
	if err != nil {
		log.Fatal(err)
	}
	if err := s.Add("Contents", nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	r, err := cfb.OpenBytes(file.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	for path := range r.Root().All() {
		fmt.Println(path)
	}
	// Output:
	// ObjectPool
	// ObjectPool/_1234
	// ObjectPool/_1234/Contents
}

func ExampleStorageWriter_AddReaderAt() {
	content := strings.NewReader("read when the file is written")
	var file bytes.Buffer
	w := cfb.NewWriter(&file)
	if err := w.Root().AddReaderAt("large", content, content.Size()); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	r, err := cfb.OpenBytes(file.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	s, err := r.Root().OpenStream("large")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s.Size())
	// Output: 29
}

func ExampleParsePath() {
	names, err := cfb.ParsePath("%0005SummaryInformation")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%q\n", names)
	// Output: ["\x05SummaryInformation"]
}
