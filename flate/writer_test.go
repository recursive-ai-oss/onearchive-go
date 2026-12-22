package flate_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"testing"

	"recursiveai.org/go/onearchive/flate"
)

var text = bytes.Repeat([]byte("how much wood would a woodchuck chuck? "), 100)

type sink struct {
	bytes.Buffer
	closed bool
	fail   error
}

func (s *sink) Close() error { s.closed = true; return nil }

func (s *sink) Write(p []byte) (int, error) {
	if s.fail != nil {
		return 0, s.fail
	}
	return s.Buffer.Write(p)
}

func TestWriterContract(t *testing.T) {
	var out sink
	z, err := flate.NewWriter(&out, flate.DefaultLevel)
	if err != nil {
		t.Fatal(err)
	}
	z.Write(text)
	if err := z.Close(); err != nil || out.closed {
		t.Fatal(err, out.closed)
	}
	n := out.Len()
	if err := z.Close(); err != nil || out.Len() != n {
		t.Error("second Close wrote or failed", err)
	}
	if _, err := z.Write(text); err == nil {
		t.Error("write after Close")
	}
	if err := z.Flush(); err == nil {
		t.Error("flush after Close")
	}
	// An error of the output stays until Reset.
	broken := errors.New("broken")
	z.Reset(&sink{fail: broken})
	z.Write(text)
	for range 2 {
		if err := z.Close(); err != broken {
			t.Error(err)
		}
	}
	var again bytes.Buffer
	z.Reset(&again)
	z.Write(text)
	if err := z.Close(); err != nil || !bytes.Equal(again.Bytes(), out.Bytes()) {
		t.Error("after Reset:", err)
	}
	var zero flate.Writer
	zero.Reset(io.Discard)
	if _, err := zero.Write(text); err == nil {
		t.Error("the zero Writer accepted data")
	}
}

func TestBadArguments(t *testing.T) {
	for _, level := range []int{-1, 13} {
		if _, err := flate.NewWriter(io.Discard, level); err == nil {
			t.Error("accepted level", level)
		}
		if out, err := flate.Compress([]byte("x"), text, level); err == nil || string(out) != "x" {
			t.Error("compressed at level", level)
		}
	}
	if _, err := flate.NewWriter(io.Discard, 6, flate.WithStrategy(99)); err == nil {
		t.Error("accepted an unknown strategy")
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

// Compress reuses its tables, several hundred KiB at this level. The pool that
// holds them may drop them, as it does at random under the race detector, so
// only the average is bounded.
func TestCompressReusesItsState(t *testing.T) {
	dst := make([]byte, 0, flate.CompressBound(len(text)))
	if n := bytesPerRun(func() { flate.Compress(dst, text, 6) }); n > 200<<10 {
		t.Errorf("%d bytes allocated per call", n)
	}
}

func ExampleCompress() {
	packed, err := flate.Compress(nil, text, flate.BestCompression)
	if err != nil {
		fmt.Println(err)
		return
	}
	out, _ := flate.Decompress(nil, packed)
	fmt.Println(len(packed) < 100, bytes.Equal(out, text))
	// Output: true true
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	z, _ := flate.NewWriter(&buf, flate.DefaultLevel)
	io.WriteString(z, "hello, hello")
	if err := z.Close(); err != nil {
		fmt.Println(err)
	}
	out, _ := io.ReadAll(flate.NewReader(&buf))
	fmt.Println(string(out))
	// Output: hello, hello
}

func ExampleWriter_Flush() {
	var buf bytes.Buffer
	z, _ := flate.NewWriter(&buf, flate.DefaultLevel)
	r := flate.NewReader(&buf)
	p := make([]byte, 100)
	for _, msg := range []string{"first message", "second message"} {
		io.WriteString(z, msg)
		z.Flush() // the reader can now decode all of msg
		n, _ := r.Read(p)
		fmt.Println(string(p[:n]))
	}
	// Output:
	// first message
	// second message
}

func ExampleWithStrategy() {
	packed, _ := flate.Compress(nil, text, 6, flate.WithStrategy(flate.HuffmanOnly))
	full, _ := flate.Compress(nil, text, 6)
	fmt.Println(len(full) < len(packed))
	// Output: true
}

func ExampleWithWriterDictionary() {
	dict := []byte("a woodchuck")
	packed, _ := flate.Compress(nil, []byte("a woodchuck"), 6, flate.WithWriterDictionary(dict))
	out, err := flate.Decompress(nil, packed, flate.WithDictionary(dict))
	fmt.Println(len(packed), string(out), err)
	// Output: 4 a woodchuck <nil>
}
