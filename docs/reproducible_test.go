package docs_test

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"recursiveai.org/go/onearchive"
)

func Example_reproducible() {
	defer sandbox()()

	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		w, err := onearchive.NewWriter(out,
			onearchive.WithFormat(onearchive.FormatTar),
			onearchive.WithCompression(onearchive.Gzip),
			onearchive.WithNormalized(time.Time{}))
		if err != nil {
			log.Fatal(err)
		}
		if err := errors.Join(w.AddPath("photos", ""), w.Close()); err != nil {
			log.Fatal(err)
		}
		// Touching a file changes nothing.
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes("photos/cat.jpg", later, later); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Println(bytes.Equal(first.Bytes(), second.Bytes()))
	// Output: true
}
