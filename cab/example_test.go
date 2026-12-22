package cab_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"recursiveai.org/go/onearchive/cab"
)

// exampleCabinet holds two stored files.
func exampleCabinet() []byte {
	return build([]folder{stored([]byte("hello, world\n"), 32768)}, []file{
		{name: `docs\hello.txt`, size: 7},
		{name: "world.txt", offset: 7, size: 6, attributes: 0x01},
	})
}

func ExampleOpenBytes() {
	r, err := cab.OpenBytes(exampleCabinet())
	if err != nil {
		panic(err)
	}
	for e, err := range r.Entries() {
		if err != nil {
			panic(err)
		}
		content, err := e.Append(nil)
		if err != nil {
			panic(err)
		}
		fmt.Printf("%s %v %s %q\n", e.Name, e.Mode(), e.Method(), content)
	}
	// Output:
	// docs/hello.txt -rw-r--r-- stored "hello, "
	// world.txt -r--r--r-- stored "world\n"
}

func ExampleEntry_Open() {
	r, err := cab.OpenBytes(exampleCabinet())
	if err != nil {
		panic(err)
	}
	for e := range r.Entries() {
		rc, err := e.Open()
		if err != nil {
			panic(err)
		}
		if _, err := io.Copy(os.Stdout, rc); err != nil {
			panic(err)
		}
		rc.Close()
	}
	// Output: hello, world
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "cab")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "example.cab")
	if err := os.WriteFile(path, exampleCabinet(), 0o666); err != nil {
		panic(err)
	}
	r, err := cab.OpenFile(path)
	if err != nil {
		panic(err)
	}
	defer r.Close()
	h := r.Header()
	fmt.Printf("version %d.%d, %d files in %d folder\n", h.VersionMajor, h.VersionMinor, h.FileCount, h.FolderCount)
	fmt.Println(r.Folders()[0].Method, r.Folders()[0].Blocks)
	// Output:
	// version 1.3, 2 files in 1 folder
	// stored 1
}

func ExampleWithLimits() {
	_, err := cab.OpenBytes(exampleCabinet(), cab.WithLimits(cab.Limits{MaxEntries: 1}))
	fmt.Println(err)
	// Output: cab: MaxEntries exceeded: 2 is over the limit of 1
}

func ExampleProbe() {
	data := exampleCabinet()
	fmt.Println(cab.Probe(bytes.NewReader(data), int64(len(data))))
	// Output: true
}
