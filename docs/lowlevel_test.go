package docs_test

import (
	"fmt"
	"log"

	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/flate/flatecore"
)

func Example_lowLevel() {
	data := []byte("abcabcabcabc")

	var block flatecore.Block
	block.AddLiteral('a')
	block.AddLiteral('b')
	block.AddLiteral('c')
	if err := block.AddMatch(9, 3); err != nil { // 9 bytes from 3 back
		log.Fatal(err)
	}
	var out flatecore.BlockWriter
	if err := out.WriteBlock(flatecore.Auto, &block, data, true); err != nil {
		log.Fatal(err)
	}
	out.Align()

	back, err := flate.Decompress(nil, out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", back)
	// Output: abcabcabcabc
}
