package zip_test

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

func archive() []byte {
	return build("demo",
		testEntry{name: "hello.txt", data: []byte("hello\n"), method: 8},
		testEntry{name: "notes/"},
		testEntry{name: "notes/todo.txt", data: []byte("read me\n")})
}

func ExampleReader_Entries() {
	r, err := zip.OpenBytes(archive())
	if err != nil {
		fmt.Println(err)
		return
	}
	for e, err := range r.Entries() {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(e.Name, e.Size, e.Method, e.IsDir())
	}
	fmt.Println(r.Comment())
	// Output:
	// hello.txt 6 deflate false
	// notes/ 0 store true
	// notes/todo.txt 8 store false
	// demo
}

func ExampleEntry_Open() {
	data := archive()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		fmt.Println(err)
		return
	}
	for e, err := range r.Entries() {
		if err != nil || e.IsDir() {
			continue
		}
		rc, err := e.Open()
		if err != nil {
			fmt.Println(err)
			return
		}
		_, err = io.Copy(os.Stdout, rc)
		rc.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	// Output:
	// hello
	// read me
}

func ExampleEntry_Append() {
	r, _ := zip.OpenBytes(archive())
	var buf []byte // reused from one entry to the next
	for e, err := range r.Entries() {
		if err != nil {
			break
		}
		if buf, err = e.Append(buf[:0]); err != nil {
			fmt.Println(err)
			break
		}
		fmt.Printf("%s %q\n", e.Name, buf)
	}
	// Output:
	// hello.txt "hello\n"
	// notes/ ""
	// notes/todo.txt "read me\n"
}

func ExampleEntry_OpenRaw() {
	r, _ := zip.OpenBytes(archive())
	for e := range r.Entries() {
		raw, err := e.OpenRaw()
		if err != nil {
			fmt.Println(err)
			break
		}
		n, _ := io.Copy(io.Discard, raw)
		fmt.Println(e.Name, n, "stored bytes")
		break
	}
	// Output:
	// hello.txt 11 stored bytes
}

func ExampleOpenFile() {
	dir, _ := os.MkdirTemp("", "zip")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "demo.zip")
	if err := os.WriteFile(path, archive(), 0o600); err != nil {
		fmt.Println(err)
		return
	}

	r, err := zip.OpenFile(path)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer r.Close()
	fmt.Println(r.Comment())
	// Output: demo
}

func ExampleProbe() {
	data := archive()
	fmt.Println(zip.Probe(bytes.NewReader(data), int64(len(data))))
	// Output: true
}

func ExampleWithLimits() {
	_, err := zip.OpenBytes(archive(), zip.WithLimits(zip.Limits{MaxEntries: 2}))
	var le *zip.LimitError
	if errors.As(err, &le) {
		fmt.Println(le.Limit, le.Max, le.Value)
	}
	// Output: MaxEntries 2 3
}

// A lazy directory keeps memory flat however many entries there are.
func ExampleWithLazyDirectory() {
	r, _ := zip.OpenBytes(archive(), zip.WithLazyDirectory(), zip.WithLimits(zip.Limits{MaxEntries: 4_000_000}))
	n := 0
	for _, err := range r.Entries() {
		if err == nil {
			n++
		}
	}
	fmt.Println(n)
	// Output: 3
}

func ExampleStreamReader() {
	s := zip.NewStreamReader(bytes.NewReader(archive()))
	for {
		h, err := s.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		content, err := io.ReadAll(s)
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("%s %q\n", h.Name, content)
	}
	// Output:
	// hello.txt "hello\n"
	// notes/ ""
	// notes/todo.txt "read me\n"
}

func ExampleWriter_Add() {
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	h := &zip.Header{Name: "hello.txt", Method: zip.Deflate, Modified: time.Date(2024, 1, 2, 3, 4, 6, 0, time.UTC)}
	if err := w.Add(h, []byte("hello, hello, hello\n")); err != nil {
		fmt.Println(err)
	}
	if err := w.Close(); err != nil {
		fmt.Println(err)
	}
	show(out.Bytes())
	// Output: hello.txt "hello, hello, hello\n"
}

func ExampleWriter_Create() {
	var out bytes.Buffer
	w := zip.NewWriter(&out, zip.WithLevel(9))
	f, err := w.Create(&zip.Header{Name: "log.txt", Method: zip.Deflate})
	if err != nil {
		fmt.Println(err)
		return
	}
	for i := range 3 {
		fmt.Fprintln(f, "line", i)
	}
	if err := w.Close(); err != nil { // closes the entry too
		fmt.Println(err)
	}
	show(out.Bytes())
	// Output: log.txt "line 0\nline 1\nline 2\n"
}

// Entries are copied with their compressed bytes unchanged.
func ExampleWriter_Copy() {
	r, _ := zip.OpenBytes(archive())
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for e, err := range r.Entries() {
		if err != nil {
			fmt.Println(err)
			return
		}
		if e.Name == "hello.txt" {
			if err := w.Copy(e); err != nil {
				fmt.Println(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		fmt.Println(err)
	}
	show(out.Bytes())
	// Output: hello.txt "hello\n"
}

func ExampleWriter_CreateRaw() {
	data := []byte("already stored")
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	f, err := w.CreateRaw(&zip.Header{Name: "raw", Method: zip.Store, CRC32: crc32.ChecksumIEEE(data),
		CompressedSize: int64(len(data)), Size: int64(len(data))})
	if err != nil {
		fmt.Println(err)
		return
	}
	f.Write(data)
	if err := w.Close(); err != nil {
		fmt.Println(err)
	}
	show(out.Bytes())
	// Output: raw "already stored"
}

func ExampleWriter_SetComment() {
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	w.SetComment("nightly build")
	w.Close()
	r, _ := zip.OpenBytes(out.Bytes())
	fmt.Println(r.Comment())
	// Output: nightly build
}

func show(b []byte) {
	r, err := zip.OpenBytes(b)
	if err != nil {
		fmt.Println(err)
		return
	}
	for e := range r.Entries() {
		content, err := e.Append(nil)
		if err != nil {
			fmt.Println(err)
		}
		fmt.Printf("%s %q\n", e.Name, content)
	}
}

func ExampleWithRecovery() {
	data := archive()
	data = data[:bytes.Index(data, []byte("PK\x01\x02"))] // the end is lost
	r, err := zip.OpenBytes(data, zip.WithRecovery())
	if err != nil {
		fmt.Println(err)
		return
	}
	for e := range r.Entries() {
		fmt.Println(e.Name)
	}
	for _, d := range r.Damage() {
		fmt.Println(d.Kind == zip.DirectoryUnusable, d.Kind == zip.Truncated)
	}
	// Output:
	// hello.txt
	// notes/
	// notes/todo.txt
	// true false
	// false true
}
