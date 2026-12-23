package docs_test

import (
	"fmt"
	"log"

	"recursiveai.org/go/onearchive"
)

func Example_readmeExtract() {
	defer sandbox()()

	res, err := onearchive.Extract("backup.tar.gz", "out")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Extracted, "entries extracted")
	// Output: 2 entries extracted
}

func Example_readmeCreate() {
	defer sandbox()()

	w, err := onearchive.Create("photos.tar.zst")
	if err != nil {
		log.Fatal(err)
	}
	defer w.Discard() // removes the unfinished file; does nothing after Close
	if err := w.AddPath("photos", ""); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	a, err := onearchive.Open("photos.tar.zst")
	check(err)
	defer a.Close()
	for e, err := range a.Entries() {
		check(err)
		fmt.Println(e.Name)
	}
	// Output:
	// photos
	// photos/cat.jpg
	// photos/dog.jpg
}
