package cpio_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"recursiveai.org/go/onearchive/cpio"
)

// archive builds a small archive for the examples.
func archive(opts ...cpio.WriterOption) []byte {
	var b bytes.Buffer
	w := cpio.NewWriter(&b, opts...)
	if err := w.Add(&cpio.Header{Name: "etc", Type: cpio.TypeDir}, nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Add(&cpio.Header{Name: "etc/motd"}, []byte("hello\n")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func ExampleNewReader() {
	r := cpio.NewReader(bytes.NewReader(archive()))
	for {
		e, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.FileMode(), e.Size, e.Name)
	}
	// Output:
	// drwxr-xr-x 0 etc
	// -rw-r--r-- 6 etc/motd
}

func ExampleReader_Entries() {
	r := cpio.OpenBytes(archive())
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		content, err := e.Append(nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s %q\n", e.Name, content)
	}
	fmt.Println(r.Format())
	// Output:
	// etc ""
	// etc/motd "hello\n"
	// newc
}

func ExampleEntry_Open() {
	r := cpio.OpenBytes(archive())
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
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

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "cpio")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.cpio")
	if err := os.WriteFile(path, archive(), 0o600); err != nil {
		log.Fatal(err)
	}
	r, err := cpio.OpenFile(path)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	e, err := r.Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Name)
	// Output: etc
}

func ExampleWriter_Create() {
	var b bytes.Buffer
	w := cpio.NewWriter(&b, cpio.WithBlockSize(4))
	body, err := w.Create(&cpio.Header{Name: "log", Size: 8})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(body, "one\n")
	fmt.Fprint(body, "two\n")
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(b.Len())
	// Output: 248
}

// A crc archive needs the sum of a file in front of its content, so a source
// that can seek is read twice.
func ExampleWriter_AddFrom() {
	var b bytes.Buffer
	w := cpio.NewWriter(&b, cpio.WithFormat(cpio.FormatCRC), cpio.WithMaxBufferedSize(1<<20))
	src := strings.NewReader("abc")
	if err := w.AddFrom(&cpio.Header{Name: "f", Size: src.Size()}, src); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	e, err := cpio.OpenBytes(b.Bytes()).Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Checksum)
	// Output: 294
}

// Names of one file share an inode number; newc stores the content with the
// last of them.
func ExampleHeader_hardLinks() {
	var b bytes.Buffer
	w := cpio.NewWriter(&b)
	if err := w.Add(&cpio.Header{Name: "one", Inode: 1, NLink: 2}, nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Add(&cpio.Header{Name: "two", Inode: 1, NLink: 2}, []byte("data")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	for e, err := range cpio.OpenBytes(b.Bytes()).Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name, e.Size, e.StoredSize, e.FromLaterLink)
	}
	// Output:
	// one 4 0 true
	// two 4 4 false
}

func ExampleWithLimits() {
	r := cpio.OpenBytes(archive(), cpio.WithLimits(cpio.Limits{MaxEntries: 1}))
	for _, err := range r.Entries() {
		if err != nil {
			fmt.Println(err)
		}
	}
	// Output: cpio: MaxEntries exceeded: 2 is over the limit of 1
}

func ExampleWithOptionalTrailer() {
	cut := archive(cpio.WithBlockSize(1))
	cut = cut[:len(cut)-124] // the trailer
	n := 0
	for _, err := range cpio.OpenBytes(cut, cpio.WithOptionalTrailer()).Entries() {
		if err != nil {
			log.Fatal(err)
		}
		n++
	}
	fmt.Println(n)
	// Output: 2
}

func ExampleWithoutChecksum() {
	data := archive(cpio.WithFormat(cpio.FormatCRC))
	data[bytes.Index(data, []byte("hello"))] = 'j'
	for _, opts := range [][]cpio.ReaderOption{nil, {cpio.WithoutChecksum()}} {
		for e, err := range cpio.OpenBytes(data, opts...).Entries() {
			if err != nil {
				log.Fatal(err)
			}
			if content, err := e.Append(nil); err != nil {
				fmt.Println(err)
			} else if len(content) > 0 {
				fmt.Printf("%q\n", content)
			}
		}
	}
	// Output:
	// cpio: entry "etc/motd": byte sum mismatch at byte offset 236
	// "jello\n"
}

func ExampleWithoutLinkContent() {
	var b bytes.Buffer
	w := cpio.NewWriter(&b)
	w.Add(&cpio.Header{Name: "one", Inode: 1, NLink: 2}, nil)
	w.Add(&cpio.Header{Name: "two", Inode: 1, NLink: 2}, []byte("data"))
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	e, err := cpio.OpenBytes(b.Bytes(), cpio.WithoutLinkContent()).Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Name, e.Size, e.LinkStub)
	// Output: one 0 true
}

func ExampleReader_NextContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cpio.OpenBytes(archive()).NextContext(ctx)
	fmt.Println(err)
	// Output: context canceled
}

func ExampleWriter_AddContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := cpio.NewWriter(io.Discard)
	fmt.Println(w.AddContext(ctx, &cpio.Header{Name: "f"}, []byte("data")))
	// Output: context canceled
}

func ExampleProbe() {
	data := archive()
	fmt.Println(cpio.Probe(bytes.NewReader(data), int64(len(data))))
	// Output: true
}
