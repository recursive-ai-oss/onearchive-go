package bzip2core_test

import (
	"fmt"
	"strings"

	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/bzip2/bzip2core"
)

// A compressor made of the parts, which ends a block at every line.
func Example() {
	var (
		runs   bzip2core.RunEncoder
		sorter bzip2core.BlockSorter
		w      bzip2core.BlockWriter
		crc    uint32
	)
	w.WriteHeader(9)
	for line := range strings.Lines("one one one\ntwo two two\n") {
		runs.Reset(9) // a line this short fits one block
		runs.Write([]byte(line))
		runs.Flush()
		block, blockCRC := runs.Block()
		column := make([]byte, len(block))
		origin, err := sorter.Sort(column, block)
		if err != nil {
			panic(err)
		}
		if err := w.WriteBlock(column, origin, blockCRC); err != nil {
			panic(err)
		}
		crc = bzip2core.CombineCRC(crc, blockCRC)
	}
	w.WriteEnd(crc)

	plain, err := bzip2.Decompress(nil, w.Bytes())
	fmt.Printf("%q %v\n", plain, err)
	// Output: "one one one\ntwo two two\n" <nil>
}

// The block sort and its inverse.
func ExampleBlockSorter() {
	var s bzip2core.BlockSorter
	column := make([]byte, 6)
	origin, err := s.Sort(column, []byte("banana"))
	if err != nil {
		panic(err)
	}
	block := make([]byte, 6)
	err = bzip2core.Inverse(block, column, origin)
	fmt.Printf("%s %d %s %v\n", column, origin, block, err)
	// Output: nnbaaa 3 banana <nil>
}
