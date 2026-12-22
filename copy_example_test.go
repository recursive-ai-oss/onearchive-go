package onearchive_test

import (
	"bytes"
	"fmt"
	"io"
	"log"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/zip"
)

// sample makes a small archive.
func sample(opts ...onearchive.CreateOption) []byte {
	var b bytes.Buffer
	w, err := onearchive.NewWriter(&b, opts...)
	if err != nil {
		log.Fatal(err)
	}
	for _, name := range []string{"notes.txt", "old.log"} {
		if err := w.Add(&onearchive.Entry{Name: name}, []byte("in "+name)); err != nil {
			log.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// Rewriting an archive without one of its entries, and keeping all that its
// format records about the others.
func ExampleWriter_Copy() {
	a, err := onearchive.OpenBytes(sample(onearchive.WithFormat(onearchive.FormatZip), onearchive.WithComment("kept")))
	if err != nil {
		log.Fatal(err)
	}
	var out bytes.Buffer
	w, err := onearchive.NewWriter(&out, onearchive.WithFormat(a.Format()))
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		if e.Name != "old.log" {
			if err := w.Copy(e); err != nil {
				log.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	b, err := onearchive.OpenBytes(out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(b.Comment())
	for e, err := range b.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name)
	}
	// Output:
	// kept
	// notes.txt
}

func ExampleArchive_OpenName() {
	a, err := onearchive.OpenBytes(sample(onearchive.WithCompression(onearchive.Gzip)))
	if err != nil {
		log.Fatal(err)
	}
	rc, err := a.OpenName("old.log")
	if err != nil {
		log.Fatal(err)
	}
	defer rc.Close()
	content, err := io.ReadAll(rc)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(content))
	// Output: in old.log
}

func ExampleArchive_Comment() {
	a, err := onearchive.OpenBytes(sample(onearchive.WithFormat(onearchive.FormatZip), onearchive.WithComment("nightly")))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(a.Comment())
	// Output: nightly
}

func ExampleWithZipMethod() {
	data := sample(onearchive.WithFormat(onearchive.FormatZip), onearchive.WithZipMethod(zip.Zstd))
	r, err := zip.OpenBytes(data)
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name, e.Method)
	}
	// Output:
	// notes.txt zstd
	// old.log zstd
}
