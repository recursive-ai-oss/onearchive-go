package ar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/internal/stream"
)

var forms = []Format{FormatGNU, FormatBSD, FormatCommon}

func write(t testing.TB, opts []WriterOption, add func(w *Writer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	w := NewWriter(&b, opts...)
	if err := add(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type onlyReader struct{ io.Reader }

// Every name a form takes is read back, whatever it looks like.
func TestNamesRoundTrip(t *testing.T) {
	names := []string{"a", "n234567890abcde", "n234567890abcdef", "n234567890abcdefg", "two words", "x ",
		"x/", "d/f", "dir/sub/a-long-file-name.o", "/12", "/abc", "/", "//", "/SYM64/", "#1/5", "#1/", "ü-日.txt",
		"caf\xe9", "a long name \xff\xfe here"}
	for _, f := range forms {
		var taken []string
		data := write(t, []WriterOption{WithFormat(f)}, func(w *Writer) error {
			for _, n := range names {
				err := w.Add(&Header{Name: n}, []byte("abc"))
				switch {
				case err == nil:
					taken = append(taken, n)
				case f != FormatCommon || !errors.Is(err, ErrHeader):
					return err
				}
			}
			return nil
		})
		if f != FormatCommon && len(taken) != len(names) {
			t.Fatal(f, "names refused")
		}
		var got []string
		for e, err := range OpenBytes(data).Entries() {
			if err != nil {
				t.Fatal(f, err, got)
			}
			content, err := e.Append(nil)
			if err != nil || string(content) != "abc" {
				t.Fatalf("%v %q: %q, %v", f, e.RawName, content, err)
			}
			got = append(got, string(e.RawName))
		}
		if !slices.Equal(got, taken) {
			t.Errorf("%v: %q, want %q", f, got, taken)
		}
	}
}

func TestRawNameKeptUnlessRenamed(t *testing.T) {
	data := write(t, nil, func(w *Writer) error { return w.Add(&Header{Name: "n\xff"}, nil) })
	e, err := OpenBytes(data).Next()
	if err != nil || e.Name != "nÿ" {
		t.Fatal(e, err)
	}
	again := write(t, nil, func(w *Writer) error { return w.Add(&e.Header, nil) })
	if !bytes.Equal(again, data) {
		t.Errorf("rewritten as %q", again)
	}
	e.Name = "other"
	if renamed := write(t, nil, func(w *Writer) error { return w.Add(&e.Header, nil) }); !bytes.Contains(renamed, []byte("other/")) {
		t.Errorf("renamed as %q", renamed)
	}
}

func TestWriterRefuses(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b)
	for _, c := range []struct {
		h    Header
		want error
	}{
		{Header{Name: ""}, ErrHeader},
		{Header{Name: "a\x00b"}, ErrHeader},
		{Header{Name: "a\nb"}, ErrHeader},
		{Header{Name: "f", UID: 1_000_000}, ErrHeader},
		{Header{Name: "f", GID: -1}, ErrHeader},
		{Header{Name: "f", Modified: time.Unix(-1, 0)}, ErrHeader},
		{Header{Name: "f", Size: 10_000_000_000}, ErrHeader},
		{Header{Name: "f", Size: -1}, ErrHeader},
		{Header{Name: "f", Type: os.ModeSymlink}, ErrUnsupported},
	} {
		if _, err := w.Create(&c.h); !errors.Is(err, c.want) {
			t.Errorf("%q: %v", c.h.Name, err)
		}
	}
	if err := errors.Join(w.Add(&Header{Name: "ok"}, nil), w.Close()); err != nil {
		t.Fatal(err)
	}
	if got := b.Len(); got != len(magic)+headerLen {
		t.Errorf("refused headers left %d bytes", got)
	}
	for _, o := range [][]WriterOption{{WithFormat(9)}, {WithFormat(FormatBSD), WithSymbolTable(nil)}} {
		if err := NewWriter(io.Discard, o...).Close(); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%v", err)
		}
	}
}

func TestShortEntry(t *testing.T) {
	for _, f := range forms {
		w := NewWriter(io.Discard, WithFormat(f))
		e, err := w.Create(&Header{Name: "f", Size: 2})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := e.Write([]byte("abc")); n != 2 || err != ErrWriteTooLong {
			t.Errorf("Write = %d, %v", n, err)
		}
		e, _ = w.Create(&Header{Name: "g", Size: 2})
		if err := e.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Close = %v", err)
		}
		if err := w.Close(); err == nil {
			t.Error("closed an archive with a short entry")
		}
	}
}

// A GNU archive larger than any buffer is the same held in memory or in a file.
func TestLargeAndSpooled(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789abcdef"), 1<<16+1)[:1<<20+1]
	add := func(w *Writer) error {
		var errs []error
		for i := range 18 {
			errs = append(errs, w.AddFrom(&Header{Name: "a-long-member-name-" + string(rune('a'+i)),
				Size: int64(len(content))}, bytes.NewReader(content)))
		}
		return errors.Join(errs...)
	}
	inMemory := write(t, nil, add)

	spool, err := os.CreateTemp(t.TempDir(), "spool")
	if err != nil {
		t.Fatal(err)
	}
	defer spool.Close()
	spool.WriteString("kept")
	spooled := write(t, []WriterOption{WithSpool(spool)}, add)
	if !bytes.Equal(inMemory, spooled) {
		t.Fatal("the spool changes the archive")
	}
	n := 0
	for e, err := range OpenBytes(spooled).Entries() {
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.Append(nil)
		if err != nil || !bytes.Equal(got, content) {
			t.Fatal(e.Name, err)
		}
		n++
	}
	if n != 18 {
		t.Fatal(n, "members")
	}
}

// member returns a header and data as stored, whatever the name field says.
func member(field, data string) string {
	return string(header(field, "0", "0", "0", "100644", int64(len(data)))) + data + string(pad(len(data)))
}

func TestCraftedInput(t *testing.T) {
	table := member("//", "a-long-name/\n")
	for name, c := range map[string]struct {
		data string
		opts []ReaderOption
		want error
	}{
		"reference without a table": {member("/0", "x"), nil, ErrFormat},
		"reference past the table":  {table + member("/13", "x"), nil, ErrFormat},
		"huge reference":            {table + member("/99999999999999", "x"), nil, ErrFormat},
		"table without a line end":  {member("//", "abc") + member("/0", "x"), nil, ErrFormat},
		"long table without a line end": {member("//", strings.Repeat("a", 9000)) + member("/0", "x"),
			nil, ErrLimit},
		"name longer than member":  {member("#1/9", "abc"), nil, ErrFormat},
		"name length not a number": {member("#1/x", "abc"), nil, ErrFormat},
		"lying size":               {string(header("f/", "0", "0", "0", "0", 9_999_999_999)) + "x", nil, ErrLimit},
		"lying table size":         {string(header("//", "", "", "", "", 9_999_999_999)) + "x", nil, ErrLimit},
		"lying table size, no limit": {string(header("//", "", "", "", "", 9_999_999_999)) + "x",
			[]ReaderOption{WithMaxNameTableSize(Unlimited)}, ErrFormat},
		"lying name length": {string(header("#1/999999999", "0", "0", "0", "0", 999999999)) + "x", nil, ErrLimit},
		"entries":           {member("a/", "") + member("b/", ""), []ReaderOption{WithLimits(Limits{MaxEntries: 1})}, ErrLimit},
		"tables count":      {table + member("b/", ""), []ReaderOption{WithLimits(Limits{MaxEntries: 1})}, ErrLimit},
		"entry size":        {member("a/", "12"), []ReaderOption{WithLimits(Limits{MaxEntrySize: 1})}, ErrLimit},
		"total size": {member("a/", "12") + member("b/", "12"),
			[]ReaderOption{WithLimits(Limits{MaxTotalSize: 3})}, ErrLimit},
		"name length": {table + member("/0", ""), []ReaderOption{WithLimits(Limits{MaxNameLength: 5})}, ErrLimit},
		"name depth":  {member("a/b/", ""), []ReaderOption{WithLimits(Limits{MaxNameDepth: 1})}, ErrLimit},
		"truncated":   {member("a/", "1234")[:headerLen+2], nil, ErrFormat},
	} {
		for _, src := range []io.Reader{strings.NewReader(magic + c.data), onlyReader{strings.NewReader(magic + c.data)}} {
			var err error
			for _, err = range NewReader(src, c.opts...).Entries() {
				if err != nil {
					break
				}
			}
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %v, want %v", name, err, c.want)
			}
		}
	}
}

func TestSpecialMembers(t *testing.T) {
	data := write(t, []WriterOption{WithSymbolTable([]byte{0, 0, 0})}, func(w *Writer) error {
		return w.Add(&Header{Name: "a-very-long-member-name"}, []byte("x"))
	})
	for _, src := range []io.Reader{bytes.NewReader(data), onlyReader{bytes.NewReader(data)}} {
		var kinds []string
		var sizes []int
		for e, err := range NewReader(src, WithSpecialMembers()).Entries() {
			if err != nil {
				t.Fatal(err)
			}
			content, err := e.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			kinds, sizes = append(kinds, e.Kind.String()), append(sizes, len(content))
		}
		if !slices.Equal(kinds, []string{"symbol-table", "long-name-table", "regular"}) || !slices.Equal(sizes, []int{3, 25, 1}) {
			t.Error(kinds, sizes)
		}
	}
}

func TestContextAndSequentialContent(t *testing.T) {
	data := write(t, nil, func(w *Writer) error {
		return errors.Join(w.Add(&Header{Name: "f"}, []byte("12345")), w.Add(&Header{Name: "g"}, []byte("1")))
	})
	r := NewReader(onlyReader{bytes.NewReader(data)})
	first, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := first.Open()
	if err != nil {
		t.Fatal(err)
	}
	rc.Read(make([]byte, 2))
	if _, err := first.Open(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("second Open = %v", err)
	}
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 2)); err == nil {
		t.Error("read after Next")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.NextContext(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("NextContext = %v", err)
	}
	if err := NewWriter(io.Discard).CloseContext(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("CloseContext = %v", err)
	}
}

type closer struct {
	bytes.Buffer
	closed bool
}

func (c *closer) Close() error { c.closed = true; return nil }

func TestCloseLeavesTheCallersStream(t *testing.T) {
	var c closer
	w := NewWriter(&c)
	if err := errors.Join(w.Add(&Header{Name: "f"}, nil), w.Close()); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&c)
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || c.closed {
		t.Errorf("closed %v, %v", c.closed, err)
	}
}

func FuzzReader(f *testing.F) {
	for _, form := range forms {
		data := write(f, []WriterOption{WithFormat(form)}, func(w *Writer) error {
			w.Add(&Header{Name: "a-very-long-member-name"}, []byte("abc"))
			return w.Add(&Header{Name: "b"}, []byte("data"))
		})
		f.Add(data)
		f.Add(data[:len(data)*2/3])
	}
	f.Add([]byte(magic + member("/", "1234") + member("//", "x/\n") + member("/0", "y")))
	f.Add([]byte(magic + member("#1/4", "ab\x00\x00c")))
	f.Add([]byte(thinMagic))
	limits := Limits{MaxEntries: 100, MaxTotalSize: 1 << 16}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, src := range []io.Reader{bytes.NewReader(data), onlyReader{bytes.NewReader(data)}} {
			for e, err := range NewReader(src, WithLimits(limits), WithSpecialMembers()).Entries() {
				if err == nil {
					_, err = e.Append(nil)
				}
				if err != nil {
					if !errors.Is(err, ErrFormat) && !errors.Is(err, ErrLimit) && !errors.Is(err, ErrUnsupported) {
						t.Fatalf("untyped error: %v", err)
					}
					break
				}
			}
		}
	})
}

// Any number of members may refer to one long name of the table. Listing them
// keeps the name's stored bytes for each, which a caller may change, but one
// string for all.
func TestListingHoldsOneStringPerTableName(t *testing.T) {
	const members = 2000
	// The longest names the limit admits: as UTF-8, and as Latin-1, which
	// decodes to two bytes each.
	for _, long := range []string{strings.Repeat("n", 4090), strings.Repeat("\xe9", 2045)} {
		length := len(long)
		var b bytes.Buffer
		member := func(name, data string) {
			fmt.Fprintf(&b, "%-16s%-12d%-6d%-6d%-8s%-10d`\n%s", name, 0, 0, 0, "100644", len(data), data)
			if len(data)%2 != 0 {
				b.WriteByte('\n')
			}
		}
		b.WriteString("!<arch>\n")
		member("//", long+"/\n")
		for range members {
			member("/0", "")
		}

		entries := make([]*Entry, 0, members)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for e, err := range OpenBytes(b.Bytes()).Entries() {
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, e)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		held := int64(after.HeapAlloc) - int64(before.HeapAlloc)
		// A string for each member would make it at least 2*length each.
		if limit := int64(members * length * 3 / 2); held > limit {
			t.Errorf("%d members hold %d bytes, want at most %d", members, held, limit)
		}

		first, second := entries[0], entries[1]
		if len(entries) != members || first.Name != stream.DecodeName([]byte(long)) || second.Name != first.Name {
			t.Fatalf("%d entries, names of %d and %d bytes", len(entries), len(first.Name), len(second.Name))
		}
		first.RawName[0] = 'x'
		if string(second.RawName) != long {
			t.Error("members share RawName")
		}
	}
}
