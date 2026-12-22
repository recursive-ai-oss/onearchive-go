package flatecore_test

import (
	"bytes"
	"fmt"
	"log"

	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/flate/flatecore"
)

// A small compressor of its own: greedy matching from a hash chain, blocks cut
// where the data changes, each written in its smallest form.
func Example() {
	data := bytes.Repeat([]byte("a compressor built from its parts. "), 1000)

	var (
		finder   = flatecore.HashChain{ShortMatches: true}
		block    flatecore.Block
		splitter flatecore.Splitter
		out      flatecore.BlockWriter
	)
	start := 0
	flush := func(end int, final bool) {
		if err := out.WriteBlock(flatecore.Auto, &block, data[start:end], final); err != nil {
			log.Fatal(err)
		}
		block.Reset()
		splitter.Reset()
		start = end
	}
	for i := 0; i < len(data); {
		length, distance, err := finder.Find(data, i, 64)
		if err != nil {
			log.Fatal(err)
		}
		if length > 0 {
			if err := block.AddMatch(length, distance); err != nil {
				log.Fatal(err)
			}
			for j := i + 1; j < i+length; j++ {
				finder.Insert(data, j)
			}
			i += length
		} else {
			block.AddLiteral(data[i])
			i++
		}
		if block.Len()%512 == 0 {
			if cut, err := splitter.ShouldSplit(&block); err != nil {
				log.Fatal(err)
			} else if cut {
				flush(i, false)
			}
		}
	}
	flush(len(data), true)
	out.Align()

	back, err := flate.Decompress(nil, out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(data), "bytes in,", len(out.Bytes()) < 300, bytes.Equal(back, data))
	// Output: 35000 bytes in, true true
}

// Reading the first symbols of a block written with the fixed codes.
func ExampleBitReader() {
	stream, err := flate.Compress(nil, []byte("Go"), 6)
	if err != nil {
		log.Fatal(err)
	}
	r := flatecore.NewBitReader(stream)
	header, err := r.Bits(3)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("final:", header&1, "type:", header>>1)

	lengths, _ := flatecore.FixedLengths()
	var table flatecore.Table
	if err := table.Build(flatecore.LiteralLengthAlphabet, lengths[:]); err != nil {
		log.Fatal(err)
	}
	for {
		s, err := r.Decode(&table)
		if err != nil {
			log.Fatal(err)
		}
		if s.Kind != flatecore.Literal {
			fmt.Println(s.Kind == flatecore.End)
			return
		}
		fmt.Printf("%c\n", s.Value)
	}
	// Output:
	// final: 1 type: 1
	// G
	// o
	// true
}

// Code lengths for measured frequencies, and the codes that go with them.
func ExampleLengthBuilder() {
	frequencies := []uint32{45, 13, 12, 16, 9, 5}
	lengths := make([]uint8, len(frequencies))
	var builder flatecore.LengthBuilder
	if err := builder.Build(lengths, frequencies, flatecore.MaxCodeLength); err != nil {
		log.Fatal(err)
	}
	codes := make([]uint16, len(lengths))
	if err := flatecore.CanonicalCodes(codes, lengths); err != nil {
		log.Fatal(err)
	}
	fmt.Println(lengths)
	// Output: [1 3 3 3 4 4]
}
