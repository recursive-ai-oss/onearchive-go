package docs_test

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/zip"
)

// sandbox makes a directory with the files the examples use and works in it.
// The function it returns goes back and removes it.
func sandbox() func() {
	old, err := os.Getwd()
	check(err)
	dir, err := os.MkdirTemp("", "onearchive")
	check(err)
	check(os.Chdir(dir))

	check(os.Mkdir("photos", 0o755))
	check(os.WriteFile(filepath.Join("photos", "cat.jpg"), []byte("not really a cat"), 0o644))
	check(os.WriteFile(filepath.Join("photos", "dog.jpg"), []byte("nor a dog"), 0o644))

	for _, name := range []string{"backup.tar.gz", "upload.zip"} {
		w, err := onearchive.Create(name)
		check(err)
		check(w.Add(&onearchive.Entry{Name: "report.txt"}, []byte("quarterly report\n")))
		check(w.Add(&onearchive.Entry{Name: "notes/todo.txt"}, []byte("write the docs\n")))
		check(w.Close())
	}

	// A zip that lost its end, and with it the central directory.
	whole := zipOf(zip.Deflate, "first.txt", "second.txt")
	cut := whole[:bytes.LastIndex(whole, []byte("PK\x03\x04"))+40]
	check(os.WriteFile("damaged.zip", cut, 0o644))

	return func() {
		check(os.Chdir(old))
		check(os.RemoveAll(dir))
	}
}

// zipOf makes a zip in memory with one entry of each name.
func zipOf(method zip.Method, names ...string) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		check(w.Add(&zip.Header{Name: name, Method: method}, []byte(strings.Repeat(name+"\n", 20))))
	}
	check(w.Close())
	return b.Bytes()
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
