package docs_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"

	"recursiveai.org/go/onearchive/zip"
)

func Example_zipRead() {
	defer sandbox()()

	r, err := zip.OpenFile("upload.zip")
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		data, err := e.Append(nil) // or e.Open() for a stream
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name, e.Method, len(data))
	}
	// Output:
	// report.txt deflate 17
	// notes/todo.txt deflate 15
}

func Example_zipWrite() {
	var out bytes.Buffer
	w := zip.NewWriter(&out)

	// A whole entry.
	h := &zip.Header{Name: "a.txt", Method: zip.Deflate}
	if err := w.Add(h, []byte("first\n")); err != nil {
		log.Fatal(err)
	}
	// A streamed one.
	f, err := w.Create(&zip.Header{Name: "b.txt", Method: zip.Deflate})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(f, "second\n"); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	r, err := zip.OpenBytes(out.Bytes())
	check(err)
	for e, err := range r.Entries() {
		check(err)
		data, err := e.Append(nil)
		check(err)
		fmt.Printf("%s %q\n", e.Name, data)
	}
	// Output:
	// a.txt "first\n"
	// b.txt "second\n"
}

func Example_zipCopy() {
	defer sandbox()()

	r, err := zip.OpenFile("upload.zip")
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		if e.Name != "report.txt" { // leave one out
			if err := w.Copy(e); err != nil {
				log.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	copied, err := zip.OpenBytes(out.Bytes())
	check(err)
	for e, err := range copied.Entries() {
		check(err)
		fmt.Println(e.Name)
	}
	// Output: notes/todo.txt
}

func Example_zipEncrypt() {
	var out bytes.Buffer
	w := zip.NewWriter(&out, zip.WithEncryption(zip.AES256, "correct horse"))
	err := w.Add(&zip.Header{Name: "a.txt", Method: zip.Deflate}, []byte("secret\n"))
	if err := errors.Join(err, w.Close()); err != nil {
		log.Fatal(err)
	}

	r, err := zip.OpenBytes(out.Bytes(), zip.WithPassword("correct horse"))
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		data, err := e.Append(nil) // a PasswordError if the password is wrong
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s", data)
	}
	// Output: secret
}

func Example_zipRecover() {
	defer sandbox()()

	r, err := zip.OpenFile("damaged.zip", zip.WithRecovery())
	if r != nil { // there can be a Reader beside an error
		defer r.Close()
	}
	if err != nil {
		log.Fatal(err)
	}
	for _, d := range r.Damage() {
		fmt.Println(d.Err) // d also has Kind, Name, Offset and Length
	}
	// Output:
	// zip: invalid data at byte offset 93: expected an end of central directory record
	// zip: entry "second.txt": truncated data at byte offset 93: expected entry data
}
