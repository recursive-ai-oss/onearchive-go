package iso9660_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/iso9660"
)

// build writes a small image for the examples.
func build(opts ...iso9660.WriterOption) []byte {
	var b bytes.Buffer
	w := iso9660.NewWriter(&b, opts...)
	if err := w.Add(&iso9660.Header{Name: "docs/Read Me.txt"}, []byte("hello\n")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func open(data []byte, opts ...iso9660.ReaderOption) *iso9660.Reader {
	r, err := iso9660.OpenBytes(data, opts...)
	if err != nil {
		log.Fatal(err)
	}
	return r
}

func ExampleNewReader() {
	data := build()
	r, err := iso9660.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.FileMode(), e.Size, e.Name)
	}
	// Output:
	// drwxr-xr-x 0 docs
	// -rw-r--r-- 6 docs/Read Me.txt
}

func ExampleEntry_Open() {
	for e := range open(build()).Entries() {
		rc, err := e.Open()
		if err != nil {
			log.Fatal(err)
		}
		if _, err := io.Copy(os.Stdout, rc); err != nil {
			log.Fatal(err)
		}
		rc.Close()
	}
	// Output: hello
}

func ExampleEntry_Append() {
	for e := range open(build()).Entries() {
		content, err := e.Append(nil)
		if err != nil {
			log.Fatal(err)
		}
		// Path is made of the plain identifiers, Name of the Rock Ridge names.
		fmt.Printf("%s %q\n", e.Path(), content)
	}
	// Output:
	// DOCS ""
	// DOCS/READ_ME.TXT;1 "hello\n"
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "iso")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.iso")
	if err := os.WriteFile(path, build(), 0o600); err != nil {
		log.Fatal(err)
	}
	r, err := iso9660.OpenFile(path)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	fmt.Println(r.Volume().VolumeID, r.Volume().RockRidge, r.Volume().Joliet)
	// Output: CDROM true true
}

func ExampleWithTree() {
	for _, tree := range []iso9660.Tree{iso9660.TreePrimary, iso9660.TreeJoliet} {
		for e := range open(build(), iso9660.WithTree(tree)).Entries() {
			if !e.IsDir() {
				fmt.Println(e.Tree, e.Identifier, "=", e.Name)
			}
		}
	}
	// Output:
	// primary READ_ME.TXT;1 = docs/Read Me.txt
	// joliet Read Me.txt;1 = docs/Read Me.txt
}

func ExampleWithoutRockRidge() {
	for e := range open(build(iso9660.WithJoliet(false)), iso9660.WithoutRockRidge()).Entries() {
		fmt.Println(e.Name)
	}
	// Output:
	// DOCS
	// DOCS/READ_ME.TXT
}

func ExampleWithRockRidge() {
	v := open(build(iso9660.WithRockRidge(false))).Volume()
	fmt.Println(v.RockRidge, v.Joliet)
	// Output: false true
}

func ExampleWithVolume() {
	when := time.Date(2020, 5, 17, 12, 0, 0, 0, time.UTC)
	v := open(build(iso9660.WithVolume(iso9660.Volume{VolumeID: "BACKUP", PublisherID: "ME", Created: when}))).Volume()
	fmt.Println(v.VolumeID, v.PublisherID, v.Created.Format(time.DateOnly))
	// Output: BACKUP ME 2020-05-17
}

func ExampleWithDefaultTime() {
	when := time.Date(2020, 5, 17, 12, 0, 0, 0, time.UTC)
	for e := range open(build(iso9660.WithDefaultTime(when))).Entries() {
		fmt.Println(e.Modified.Format(time.DateTime))
	}
	// Output:
	// 2020-05-17 12:00:00
	// 2020-05-17 12:00:00
}

func ExampleWithLevel() {
	for e := range open(build(iso9660.WithLevel(1)), iso9660.WithoutRockRidge(), iso9660.WithTree(iso9660.TreePrimary)).Entries() {
		fmt.Println(e.Identifier)
	}
	// Output:
	// DOCS
	// READ_ME.TXT;1
}

// A large image can hold its content in a file until it is written.
func ExampleWithSpool() {
	spool, err := os.CreateTemp("", "spool")
	if err != nil {
		log.Fatal(err)
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	fmt.Println(bytes.Equal(build(iso9660.WithSpool(spool)), build()))
	// Output: true
}

func ExampleWriter_Create() {
	var b bytes.Buffer
	w := iso9660.NewWriter(&b)
	body, err := w.Create(&iso9660.Header{Name: "log", Size: 8})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(body, "one\n")
	fmt.Fprint(body, "two\n")
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	for e := range open(b.Bytes()).Entries() {
		fmt.Println(e.Name, e.Size)
	}
	// Output: log 8
}

func ExampleWriter_AddFrom() {
	var b bytes.Buffer
	w := iso9660.NewWriter(&b)
	src := strings.NewReader("abc")
	if err := w.AddFrom(&iso9660.Header{Name: "f", Size: src.Size()}, src); err != nil {
		log.Fatal(err)
	}
	if err := w.Add(&iso9660.Header{Name: "g", Type: iso9660.TypeLink, Linkname: "f"}, nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	for e := range open(b.Bytes()).Entries() {
		fmt.Println(e.Name, e.Size, e.RockRidge.Links)
	}
	// Output:
	// f 3 2
	// g 3 2
}

func ExampleWithLimits() {
	_, err := iso9660.OpenBytes(build(), iso9660.WithLimits(iso9660.Limits{MaxEntries: 1}))
	fmt.Println(err)
	// Output: iso9660: MaxEntries exceeded: 2 is over the limit of 1
}

func ExampleWithMaxDirectorySize() {
	_, err := iso9660.OpenBytes(build(), iso9660.WithMaxDirectorySize(100))
	fmt.Println(err)
	// Output: iso9660: MaxDirectorySize exceeded: 2048 is over the limit of 100
}

func ExampleWithMaxSystemUseSize() {
	_, err := iso9660.OpenBytes(build(), iso9660.WithMaxSystemUseSize(16))
	fmt.Println(err != nil)
	// Output: true
}

func ExampleWithMaxContinuationBytes() {
	var b bytes.Buffer
	w := iso9660.NewWriter(&b)
	if err := w.Add(&iso9660.Header{Name: strings.Repeat("n", 300)}, nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	_, err := iso9660.OpenBytes(b.Bytes(), iso9660.WithMaxContinuationBytes(16))
	fmt.Println(err != nil)
	// Output: true
}

func ExampleNewReaderContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	data := build()
	_, err := iso9660.NewReaderContext(ctx, bytes.NewReader(data), int64(len(data)))
	fmt.Println(err)
	// Output: context canceled
}

func ExampleWriter_AddContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := iso9660.NewWriter(io.Discard)
	fmt.Println(w.AddContext(ctx, &iso9660.Header{Name: "f"}, []byte("data")))
	// Output: context canceled
}

func ExampleProbe() {
	data := build()
	fmt.Println(iso9660.Probe(bytes.NewReader(data), int64(len(data))))
	// Output: true
}
