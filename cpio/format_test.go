package cpio_test

import (
	"fmt"
	"io"

	"recursiveai.org/go/onearchive/cpio"
)

func ExampleWriter_Format() {
	fmt.Println(cpio.NewWriter(io.Discard).Format())
	// Output: newc
}
