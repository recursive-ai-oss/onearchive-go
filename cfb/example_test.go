package cfb_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"recursiveai.org/go/onearchive/cfb"
)

// An Outlook message attached to another is a whole message in a storage of its
// own, read with the same calls as the file that holds it.
func Example_embeddedMessage() {
	file := build(3, message()).file
	r, err := cfb.OpenBytes(file)
	if err != nil {
		log.Fatal(err)
	}
	attached, err := r.Root().Lookup("__attach_version1.0_#00000000/__substg1.0_3701000D")
	if err != nil {
		log.Fatal(err)
	}
	for path, e := range attached.All() {
		fmt.Println(path, e.Type, e.Size)
	}
	subject, ok := attached.Child("__substg1.0_0037001F")
	if !ok {
		log.Fatal("no subject")
	}
	b, err := subject.Append(nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(b), "bytes of UTF-16")
	// Output:
	// body stream 5000
	// __substg1.0_0037001F stream 36
	// 36 bytes of UTF-16
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "cfb")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "mail.msg")
	if err := os.WriteFile(path, build(3, message()).file, 0o600); err != nil {
		log.Fatal(err)
	}

	r, err := cfb.OpenFile(path, cfb.WithRecovery())
	// With WithRecovery a partial Reader can come with an error, and it has the
	// file open: close whatever is not nil.
	if r != nil {
		defer r.Close()
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	for e := range r.Root().Children() {
		fmt.Printf("%q %v\n", e.Name, e.IsDir())
	}
	// Output:
	// "\x05SummaryInformation" false
	// "__substg1.0_0037001F" false
	// "__attach_version1.0_#00000000" true
}

func ExampleNewReader() {
	file := build(4, message()).file
	in := bytes.NewReader(file)
	if !cfb.Probe(in, int64(len(file))) {
		log.Fatal("not a compound file")
	}
	// Raise or lower any bound; the others keep their defaults.
	r, err := cfb.NewReader(in, int64(len(file)), cfb.WithLimits(cfb.Limits{MaxTotalSize: 1 << 20}))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("version", r.Header().MajorVersion)
	// Output: version 4
}

// A stream is read as it is needed, from any position.
func ExampleEntry_OpenStream() {
	r, err := cfb.OpenBytes(build(3, message()).file)
	if err != nil {
		log.Fatal(err)
	}
	s, err := r.Root().OpenStream("\x05SummaryInformation")
	if err != nil {
		log.Fatal(err)
	}
	if _, err := s.Seek(-4, io.SeekEnd); err != nil {
		log.Fatal(err)
	}
	tail, err := io.ReadAll(s)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s.Size(), tail)
	// Output: 100 [97 98 99 100]
}

func ExampleEntry_SafeName() {
	r, err := cfb.OpenBytes(build(3, message()).file)
	if err != nil {
		log.Fatal(err)
	}
	e, ok := r.Root().Child("\x05SummaryInformation")
	if !ok {
		log.Fatal("no summary")
	}
	fmt.Println(e.SafeName())
	// Output: %0005SummaryInformation
}
