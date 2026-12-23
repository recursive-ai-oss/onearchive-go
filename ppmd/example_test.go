package ppmd_test

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"recursiveai.org/go/onearchive/ppmd"
)

var text = []byte(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 20))

func ExampleCompress() {
	p := ppmd.LevelParams(ppmd.VariantH, 5)
	packed, err := ppmd.Compress(nil, text, p)
	if err != nil {
		panic(err)
	}
	// Variant H has no end marker by default: the decoder needs the size.
	out, err := ppmd.Decompress(nil, packed, p, int64(len(text)))
	fmt.Println(len(packed) < len(text)/5, bytes.Equal(out, text), err)
	// Output: true true <nil>
}

func ExampleDecompress() {
	p := ppmd.Params{Variant: ppmd.VariantI, Order: 8}
	packed, _ := ppmd.Compress(nil, []byte("hello, hello"), p)
	// Variant I ends with a marker, so the size may be left unknown.
	out, err := ppmd.Decompress(nil, packed, p, -1)
	fmt.Printf("%s %v\n", out, err)
	// Output: hello, hello <nil>
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	p := ppmd.Params{Variant: ppmd.VariantI}
	w, err := ppmd.NewWriter(&buf, p)
	if err != nil {
		panic(err)
	}
	io.WriteString(w, "hello, ")
	io.WriteString(w, "world")
	if err := w.Close(); err != nil {
		panic(err)
	}

	r, err := ppmd.NewReader(&buf, p, -1)
	if err != nil {
		panic(err)
	}
	out, err := io.ReadAll(r)
	fmt.Printf("%s %v\n", out, err)
	// Output: hello, world <nil>
}

func ExampleWithEndMarker() {
	p := ppmd.Params{}
	packed, _ := ppmd.Compress(nil, []byte("abc"), p, ppmd.WithEndMarker(true))
	out, err := ppmd.Decompress(nil, packed, p, -1)
	fmt.Printf("%s %v\n", out, err)
	// Output: abc <nil>
}

func ExampleWithLimits() {
	p := ppmd.Params{Memory: 64 << 20}
	_, err := ppmd.Decompress(nil, nil, p, 100, ppmd.WithLimits(ppmd.Limits{MaxMemory: 16 << 20}))
	fmt.Println(err)
	// Output: ppmd: MaxMemory exceeded: 67108864 is over the limit of 16777216
}

func ExampleParseProperties() {
	// The properties of a 7z PPMd coder: order 6, 16 MiB.
	p, err := ppmd.ParseProperties([]byte{6, 0, 0, 0, 1})
	fmt.Println(p.Variant, p.Order, p.Memory>>20, err)
	// Output: H 6 16 <nil>
}

func ExampleParseZipHeader() {
	// The first two bytes of a zip method 98 entry.
	p, err := ppmd.ParseZipHeader([]byte{0xf7, 0x00})
	fmt.Println(p.Variant, p.Order, p.Memory>>20, p.Restore == ppmd.Restart, err)
	// Output: I 8 16 true <nil>
}

func ExampleParams_AppendProperties() {
	b, err := ppmd.LevelParams(ppmd.VariantH, 1).AppendProperties(nil)
	fmt.Printf("%x %v\n", b, err)
	// Output: 0400001000 <nil>
}

func ExampleParams_AppendZipHeader() {
	b, err := ppmd.LevelParams(ppmd.VariantI, 9).AppendZipHeader(nil)
	fmt.Printf("%x %v\n", b, err)
	// Output: fb1f <nil>
}

func ExampleParams_ForSize() {
	p := ppmd.LevelParams(ppmd.VariantH, 9).ForSize(100_000)
	fmt.Println(p.Memory >> 20)
	// Output: 2
}

func ExampleLevelParams() {
	fmt.Printf("%+v\n", ppmd.LevelParams(ppmd.VariantI, 7))
	// Output: {Variant:I Order:10 Memory:67108864 Restore:cut off}
}

func ExampleReader_ResetParams() {
	p := ppmd.Params{}
	packed, _ := ppmd.Compress(nil, []byte("again"), p)
	var r ppmd.Reader
	for range 2 {
		if err := r.ResetParams(bytes.NewReader(packed), p, 5); err != nil {
			panic(err)
		}
		out, _ := io.ReadAll(&r)
		fmt.Printf("%s\n", out)
	}
	// Output:
	// again
	// again
}
