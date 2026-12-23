package docs_test

import (
	"errors"
	"fmt"
	"log"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/zstd"
)

func Example_formatError() {
	_, err := gzip.Decompress(nil, []byte("this is not gzip data"))
	var bad *gzip.FormatError
	if errors.As(err, &bad) {
		fmt.Println(bad.Format, errors.Is(err, onearchive.ErrFormat))
	}
	// Output: gzip true
}

func Example_limitError() {
	packed, err := zstd.Compress(nil, make([]byte, 1<<20), 3)
	if err != nil {
		log.Fatal(err)
	}
	_, err = zstd.Decompress(nil, packed, zstd.WithLimits(zstd.Limits{MaxTotalSize: 1000}))
	var over *zstd.LimitError
	if errors.As(err, &over) {
		fmt.Println(over.Limit, over.Max)
	}
	// Output: MaxTotalSize 1000
}
