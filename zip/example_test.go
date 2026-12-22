package zip_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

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
