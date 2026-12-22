package filter_test

import (
	"bytes"
	"fmt"
	"io"

	"recursiveai.org/go/onearchive/filter"
)

func ExampleNewEncoder() {
	// Two x86 calls of the same function, from different places.
	code := []byte{0xE8, 0x20, 0, 0, 0, 0x90, 0x90, 0x90, 0xE8, 0x18, 0, 0, 0}
	enc, err := filter.NewEncoder(filter.X86, 0)
	if err != nil {
		panic(err)
	}
	n := enc.Convert(code)
	fmt.Printf("%d of %d converted: % x\n", n, len(code), code)
	// Output: 13 of 13 converted: e8 25 00 00 00 90 90 90 e8 25 00 00 00
}

func ExampleNewDecoder() {
	code := []byte{0xE8, 0x25, 0, 0, 0}
	dec, err := filter.NewDecoder(filter.X86, 0)
	if err != nil {
		panic(err)
	}
	dec.Convert(code)
	fmt.Printf("% x\n", code)
	// Output: e8 20 00 00 00
}

func ExampleNewDeltaEncoder() {
	samples := []byte{10, 20, 30, 40, 50}
	delta, err := filter.NewDeltaEncoder(1)
	if err != nil {
		panic(err)
	}
	delta.Convert(samples)
	fmt.Println(samples)
	// Output: [10 10 10 10 10]
}

func ExampleNewDeltaDecoder() {
	differences := []byte{10, 10, 10, 10, 10}
	delta, err := filter.NewDeltaDecoder(1)
	if err != nil {
		panic(err)
	}
	delta.Convert(differences)
	fmt.Println(differences)
	// Output: [10 20 30 40 50]
}

func ExampleNewWriter() {
	delta, err := filter.NewDeltaEncoder(2)
	if err != nil {
		panic(err)
	}
	var out bytes.Buffer
	w := filter.NewWriter(&out, delta)
	w.Write([]byte{1, 100, 2, 101, 3, 102})
	if err := w.Close(); err != nil {
		panic(err)
	}
	fmt.Println(out.Bytes())
	// Output: [1 100 1 1 1 1]
}

func ExampleNewReader() {
	delta, err := filter.NewDeltaDecoder(2)
	if err != nil {
		panic(err)
	}
	r := filter.NewReader(bytes.NewReader([]byte{1, 100, 1, 1, 1, 1}), delta)
	out, err := io.ReadAll(r)
	if err != nil {
		panic(err)
	}
	fmt.Println(out)
	// Output: [1 100 2 101 3 102]
}
