package docs_test

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing/fstest"

	"recursiveai.org/go/onearchive"
)

func Example_newWriter() {
	defer sandbox()()

	var out bytes.Buffer
	w, err := onearchive.NewWriter(&out,
		onearchive.WithFormat(onearchive.FormatZip), onearchive.WithLevel(9))
	if err != nil {
		log.Fatal(err)
	}
	err = errors.Join(
		w.AddPath("photos", "pictures"), // a file or a tree from disk, renamed
		w.AddFS(fstest.MapFS{"config.json": {Data: []byte("{}")}}),
		w.Add(&onearchive.Entry{Name: "hello.txt"}, []byte("hello\n")),
		w.AddFrom(&onearchive.Entry{Name: "log.txt"}, strings.NewReader("started\n")),
		w.Close())
	if err != nil {
		log.Fatal(err)
	}

	a, err := onearchive.OpenBytes(out.Bytes())
	check(err)
	for e, err := range a.Entries() {
		check(err)
		fmt.Println(e.Name)
	}
	// Output:
	// pictures
	// pictures/cat.jpg
	// pictures/dog.jpg
	// config.json
	// hello.txt
	// log.txt
}

func Example_convert() {
	defer sandbox()()

	a, err := onearchive.Open("backup.tar.gz")
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	w, err := onearchive.Create("backup.7z")
	if err != nil {
		log.Fatal(err)
	}
	defer w.Discard()
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		if err := w.Copy(e); err != nil {
			log.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(w.Format())
	// Output: 7z
}
