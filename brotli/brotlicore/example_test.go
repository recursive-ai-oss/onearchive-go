package brotlicore_test

import (
	"bytes"
	"fmt"
	"strings"

	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/brotli/brotlicore"
)

// huffmanOnly writes a Brotli stream that codes each byte of data with one
// prefix code and looks for no repeats (RFC 7932 9). data must be from 1090 to
// 2113 bytes long, the lengths that insert length code 20 covers.
func huffmanOnly(data []byte) ([]byte, error) {
	freq := make([]uint32, 256)
	for _, c := range data {
		freq[c]++
	}
	lengths, codes := make([]uint8, 256), make([]uint16, 256)
	var builder brotlicore.LengthBuilder
	if err := builder.Build(lengths, freq, brotlicore.MaxCodeLength); err != nil {
		return nil, err
	}
	if err := brotlicore.CanonicalCodes(codes, lengths); err != nil {
		return nil, err
	}

	var w brotlicore.BitWriter
	bits := func(v uint32, n int) { _ = w.WriteBits(v, n) } // n is within range
	bits(0, 1)                                              // a window of 16 bits
	bits(1, 1)                                              // the last meta-block
	bits(0, 1)                                              // and not an empty one
	bits(0, 2)                                              // its length in 4 nibbles
	bits(uint32(len(data)-1), 16)
	bits(0, 3) // one block type each of literals, commands and distances
	bits(0, 6) // NPOSTFIX and NDIRECT
	bits(0, 2) // the context mode, of no account with one literal code
	bits(0, 2) // one literal code and one distance code
	if err := w.WriteCode(lengths); err != nil {
		return nil, err
	}
	// One command: insert every byte. Symbol 480 is insert length code 20; a
	// code of one symbol takes no bits, and so does the distance code.
	commands := make([]uint8, 704)
	commands[480] = 1
	distances := make([]uint8, 64)
	distances[0] = 1
	if err := w.WriteCode(commands); err != nil {
		return nil, err
	}
	if err := w.WriteCode(distances); err != nil {
		return nil, err
	}
	bits(uint32(len(data)-1090), 10)
	if bytes.Count(data, data[:1]) == len(data) {
		lengths[data[0]] = 0 // one literal only: its code has no bits either
	}
	for _, c := range data {
		bits(uint32(codes[c]), int(lengths[c]))
	}
	w.Align()
	return w.Bytes(), nil
}

// A compressor made of the parts, read back by package brotli.
func ExampleBitWriter() {
	data := []byte(strings.Repeat("the parts of brotli, one at a time. ", 40))
	packed, err := huffmanOnly(data)
	if err != nil {
		fmt.Println(err)
		return
	}
	plain, err := brotli.Decompress(nil, packed)
	fmt.Println(len(data), len(packed) < len(data)*3/4, bytes.Equal(plain, data), err)
	// Output: 1440 true true <nil>
}

func ExampleTable() {
	var t brotlicore.Table
	if err := t.Build([]uint8{2, 1, 3, 3}); err != nil {
		fmt.Println(err)
		return
	}
	// The codes are 10, 0, 110 and 111, their first bit lowest in the byte.
	r := brotlicore.NewBitReader([]byte{0b11_011_0_01})
	for range 4 {
		symbol, err := r.Decode(&t)
		fmt.Println(symbol, err)
	}
	// Output:
	// 0 <nil>
	// 1 <nil>
	// 2 <nil>
	// 0 unexpected EOF
}

func ExampleAppendTransform() {
	word, _ := brotlicore.Word(4, 0)
	out, _ := brotlicore.AppendTransform(nil, word, 9)
	t, _ := brotlicore.LookupTransform(9)
	fmt.Printf("%s %s %t\n", word, out, t.Kind == brotlicore.FermentFirst)
	// Output: time Time true
}
