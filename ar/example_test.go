package ar_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"recursiveai.org/go/onearchive/ar"
)

// archive builds a small archive for the examples.
func archive(opts ...ar.WriterOption) []byte {
	var b bytes.Buffer
	w := ar.NewWriter(&b, opts...)
	if err := w.Add(&ar.Header{Name: "debian-binary"}, []byte("2.0\n")); err != nil {
		log.Fatal(err)
	}
	if err := w.Add(&ar.Header{Name: "a-rather-long-name.o"}, []byte("code")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func ExampleNewReader() {
	r := ar.NewReader(bytes.NewReader(archive()))
	for {
		e, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.FileMode(), e.Size, e.Style, e.Name)
	}
	// Output:
	// -rw-r--r-- 4 inline debian-binary
	// -rw-r--r-- 4 gnu-table a-rather-long-name.o
}

func ExampleReader_Entries() {
	for e, err := range ar.OpenBytes(archive(ar.WithFormat(ar.FormatBSD))).Entries() {
		if err != nil {
			log.Fatal(err)
		}
		content, err := e.Append(nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s %q\n", e.Name, content)
	}
	// Output:
	// debian-binary "2.0\n"
	// a-rather-long-name.o "code"
}

func ExampleEntry_Open() {
	e, err := ar.OpenBytes(archive()).Next()
	if err != nil {
		log.Fatal(err)
	}
	rc, err := e.Open()
	if err != nil {
		log.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.Copy(os.Stdout, rc); err != nil {
		log.Fatal(err)
	}
	// Output: 2.0
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "ar")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.deb")
	if err := os.WriteFile(path, archive(), 0o600); err != nil {
		log.Fatal(err)
	}
	r, err := ar.OpenFile(path)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	e, err := r.Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Name)
	// Output: debian-binary
}

func ExampleWriter_Create() {
	var b bytes.Buffer
	w := ar.NewWriter(&b)
	body, err := w.Create(&ar.Header{Name: "log", Size: 8})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(body, "one\n")
	fmt.Fprint(body, "two\n")
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(b.Len())
	// Output: 76
}

func ExampleWriter_AddFrom() {
	var b bytes.Buffer
	w := ar.NewWriter(&b, ar.WithFormat(ar.FormatCommon))
	src := strings.NewReader("abc")
	if err := w.AddFrom(&ar.Header{Name: "f", Size: src.Size()}, src); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%q\n", b.String()[b.Len()-4:])
	// Output: "abc\n"
}

// A GNU archive is written when closed. A large one can wait in a file.
func ExampleWithSpool() {
	spool, err := os.CreateTemp("", "spool")
	if err != nil {
		log.Fatal(err)
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	fmt.Println(len(archive(ar.WithSpool(spool))))
	// Output: 218
}

func ExampleWithSymbolTable() {
	data := archive(ar.WithSymbolTable([]byte{0, 0, 0, 0}))
	for e, err := range ar.OpenBytes(data, ar.WithSpecialMembers()).Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name, e.Kind)
	}
	// Output:
	// / symbol-table
	// // long-name-table
	// debian-binary regular
	// a-rather-long-name.o regular
}

func ExampleWithLimits() {
	r := ar.OpenBytes(archive(), ar.WithLimits(ar.Limits{MaxEntrySize: 3}))
	_, err := r.Next()
	fmt.Println(err)
	// Output: ar: entry "debian-binary": MaxEntrySize exceeded: 4 is over the limit of 3
}

func ExampleWithMaxNameTableSize() {
	_, err := ar.OpenBytes(archive(), ar.WithMaxNameTableSize(8)).Next()
	fmt.Println(err)
	// Output: ar: MaxNameTableSize exceeded: 22 is over the limit of 8
}

func ExampleReader_NextContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ar.OpenBytes(archive()).NextContext(ctx)
	fmt.Println(err)
	// Output: context canceled
}

func ExampleWriter_AddContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := ar.NewWriter(io.Discard)
	fmt.Println(w.AddContext(ctx, &ar.Header{Name: "f"}, []byte("data")))
	// Output: context canceled
}

func ExampleProbe() {
	data := archive()
	fmt.Println(ar.Probe(bytes.NewReader(data), int64(len(data))))
	// Output: true
}
