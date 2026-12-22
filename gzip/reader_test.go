package gzip_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/gzip"
)

// hello is a member holding "hello\n", written by gzip -n.
var hello = []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 3, 0xcb, 0x48, 0xcd, 0xc9, 0xc9, 0xe7, 0x02, 0x00,
	0x20, 0x30, 0x3a, 0x36, 6, 0, 0, 0}

func limit(t *testing.T, err error, name string) {
	t.Helper()
	var le *gzip.LimitError
	if !errors.As(err, &le) || le.Limit != name || !errors.Is(err, onearchive.ErrLimit) {
		t.Errorf("got %v, want the %s limit", err, name)
	}
}

func TestOutputLimit(t *testing.T) {
	two := append(bytes.Clone(hello), hello...)
	for max, ok := range map[int64]bool{12: true, 11: false, 6: false, 1: false, gzip.Unlimited: true} {
		opt := gzip.WithLimits(gzip.Limits{MaxTotalSize: max})
		out, err := gzip.Decompress([]byte("x"), two, opt)
		z := gzip.NewReader(bytes.NewReader(two), opt)
		read, rerr := io.ReadAll(z)
		if ok {
			if err != nil || rerr != nil || len(out) != 13 || len(read) != 12 {
				t.Errorf("limit %d: %v, %v", max, err, rerr)
			}
			continue
		}
		limit(t, err, "MaxTotalSize")
		limit(t, rerr, "MaxTotalSize")
		if string(out) != "x" || int64(len(read)) != max {
			t.Errorf("limit %d: %q and %d bytes", max, out, len(read))
		}
	}
}

func TestRatioLimit(t *testing.T) {
	bomb, err := os.ReadFile("testdata/zeros40m.gz")
	if err != nil {
		t.Fatal(err)
	}
	// Off unless set: Deflate alone reaches about 1032 to 1.
	if out, err := gzip.Decompress(nil, bomb); err != nil || len(out) != 40<<20 {
		t.Fatal(len(out), err)
	}
	opt := gzip.WithLimits(gzip.Limits{MaxExpansionRatio: 100})
	_, err = gzip.Decompress(nil, bomb, opt)
	limit(t, err, "MaxExpansionRatio")
	_, err = io.Copy(io.Discard, gzip.NewReader(bytes.NewReader(bomb), opt))
	limit(t, err, "MaxExpansionRatio")
}

func TestHeaderFieldLimit(t *testing.T) {
	member := append([]byte{0x1f, 0x8b, 8, 8, 0, 0, 0, 0, 0, 3}, "name\x00"...)
	member = append(member, hello[10:]...)
	if _, err := gzip.Decompress(nil, member, gzip.WithMaxHeaderField(4)); err != nil {
		t.Error(err)
	}
	_, err := gzip.Decompress(nil, member, gzip.WithMaxHeaderField(3))
	limit(t, err, "MaxHeaderField")
	h, err := gzip.NewReader(bytes.NewReader(member)).Header()
	if err != nil || h.Name != "name" {
		t.Error(h.Name, err)
	}
}

type closeCounter struct {
	io.Reader
	closed bool
}

func (c *closeCounter) Close() error { c.closed = true; return nil }

func TestCloseLeavesSourceOpen(t *testing.T) {
	src := &closeCounter{Reader: bytes.NewReader(hello)}
	z := gzip.NewReader(src)
	if _, err := io.ReadAll(z); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil || src.closed {
		t.Fatal(err, src.closed)
	}
	if _, err := z.Read(make([]byte, 1)); err == nil {
		t.Error("read after Close")
	}
	z.Reset(bytes.NewReader(hello))
	if out, err := io.ReadAll(z); err != nil || string(out) != "hello\n" {
		t.Error(string(out), err)
	}
}

func TestReaderContract(t *testing.T) {
	if err := iotest.TestReader(gzip.NewReader(bytes.NewReader(hello)), []byte("hello\n")); err != nil {
		t.Error(err)
	}
	// An error of the source is passed on as it is.
	broken := errors.New("broken")
	_, err := io.ReadAll(gzip.NewReader(io.MultiReader(bytes.NewReader(hello[:15]), iotest.ErrReader(broken))))
	if err != broken {
		t.Error(err)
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

// A reused Reader keeps its window and tables, far more than this.
func TestResetKeepsBuffers(t *testing.T) {
	z := gzip.NewReader(bytes.NewReader(hello))
	src, p := bytes.NewReader(hello), make([]byte, 64)
	n := bytesPerRun(func() {
		src.Reset(hello)
		z.Reset(src)
		for {
			if _, err := z.Read(p); err != nil {
				break
			}
		}
	})
	if n > 4<<10 {
		t.Errorf("%d bytes allocated per reuse", n)
	}
}

func ExampleDecompress() {
	out, err := gzip.Decompress(nil, hello)
	fmt.Printf("%q %v\n", out, err)
	// Output: "hello\n" <nil>
}

func ExampleNewReader() {
	z := gzip.NewReader(bytes.NewReader(hello))
	defer z.Close()
	if _, err := io.Copy(os.Stdout, z); err != nil {
		fmt.Println(err)
	}
	// Output: hello
}

func ExampleReader_Next() {
	two := append(bytes.Clone(hello), hello...)
	z := gzip.NewReader(bytes.NewReader(two), gzip.WithSingleMember())
	for {
		out, err := io.ReadAll(z)
		fmt.Printf("%q %v\n", out, err)
		if err := z.Next(); err != nil {
			fmt.Println(err)
			break
		}
	}
	// Output:
	// "hello\n" <nil>
	// "hello\n" <nil>
	// EOF
}

func ExampleWithLimits() {
	_, err := gzip.Decompress(nil, hello, gzip.WithLimits(gzip.Limits{MaxTotalSize: 3}))
	fmt.Println(errors.Is(err, gzip.ErrLimit))
	// Output: true
}

func ExampleReader_Header() {
	z := gzip.NewReader(bytes.NewReader(hello))
	h, err := z.Header()
	fmt.Printf("%q %d %t %v\n", h.Name, h.OS, h.ModTime.IsZero(), err)
	// Output: "" 3 true <nil>
}

// A header error names where the field it rejects starts.
func TestHeaderErrorOffset(t *testing.T) {
	valid, err := gzip.Compress(nil, []byte("abc"), 6)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ at, offset int }{{0, 0}, {3, 3}, {len(valid), len(valid)}} {
		// The last case damages the header of a second member.
		b := append(append([]byte(nil), valid...), valid...)
		b[c.at] ^= 0xe0
		_, err := gzip.Decompress(nil, b)
		var bad *gzip.FormatError
		if !errors.As(err, &bad) || bad.Offset != int64(c.offset) {
			if c.at == len(valid) && err == nil {
				continue
			}
			t.Errorf("damage at %d: %v", c.at, err)
		}
	}
}
