package rar_test

import (
	"fmt"
	"io"
	"os"

	"recursiveai.org/go/onearchive/rar"
)

// exampleArchive holds two stored files.
func exampleArchive() []byte {
	return archive(
		file{name: "docs/hello.txt", data: "hello, ", unix: true, mode: 0o100644},
		file{name: "world.txt", data: "world\n", unix: true, mode: 0o100600},
	)
}

func ExampleOpenBytes() {
	r := rar.OpenBytes(exampleArchive())
	for e, err := range r.Entries() {
		if err != nil {
			panic(err)
		}
		content, err := e.Append(nil)
		if err != nil {
			panic(err)
		}
		fmt.Printf("%s %v %q\n", e.Name, e.Mode(), content)
	}
	// Output:
	// docs/hello.txt -rw-r--r-- "hello, "
	// world.txt -rw------- "world\n"
}

func ExampleEntry_Open() {
	r := rar.OpenBytes(exampleArchive())
	for {
		e, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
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

func ExampleReader_Header() {
	h, err := rar.OpenBytes(exampleArchive()).Header()
	if err != nil {
		panic(err)
	}
	fmt.Println(h.Volume, h.Solid, h.SignatureOffset)
	// Output: false false 0
}

func ExampleWithLimits() {
	_, err := rar.OpenBytes(exampleArchive(), rar.WithLimits(rar.Limits{MaxEntrySize: 6})).Next()
	fmt.Println(err)
	// Output: rar: entry "docs/hello.txt": MaxEntrySize exceeded: 7 is over the limit of 6
}

func ExampleVolumePath() {
	fmt.Println(rar.VolumePath("backup.part1.rar", 2))
	fmt.Println(rar.VolumePath("backup.rar", 2))
	// Output:
	// backup.part3.rar
	// backup.r01
}
