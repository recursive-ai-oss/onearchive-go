package docs_test

import (
	"bytes"
	"fmt"
	"io"
	"log"

	"recursiveai.org/go/onearchive/cfb"
)

func Example_compoundFile() {
	var out bytes.Buffer
	w := cfb.NewWriter(&out)
	mail, err := w.Root().CreateStorage("Message", cfb.Metadata{})
	if err != nil {
		log.Fatal(err)
	}
	if err := mail.Add("Subject", []byte("Hello")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	r, err := cfb.OpenBytes(out.Bytes()) // or cfb.OpenFile(path)
	if err != nil {
		log.Fatal(err)
	}
	for path, e := range r.Root().All() {
		fmt.Println(path, e.Type, e.Size)
	}
	stream, err := r.Root().OpenStream("Message/Subject")
	if err != nil {
		log.Fatal(err)
	}
	subject, err := io.ReadAll(stream)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", subject)

	var edited bytes.Buffer
	w2 := cfb.NewWriter(&edited)
	message, ok := r.Root().Child("Message")
	if !ok {
		log.Fatal("no message")
	}
	if err := w2.Root().CopyFrom(message); err != nil { // the message becomes the root
		log.Fatal(err)
	}
	if err := w2.Close(); err != nil {
		log.Fatal(err)
	}

	copied, err := cfb.OpenBytes(edited.Bytes())
	check(err)
	for path := range copied.Root().All() {
		fmt.Println("copy:", path)
	}
	// Output:
	// Message storage 0
	// Message/Subject stream 5
	// Hello
	// copy: Subject
}
