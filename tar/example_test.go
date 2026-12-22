package tar_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"recursiveai.org/go/onearchive/tar"
)

// archive builds a small archive for the examples.
func archive() []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	err := errors.Join(
		w.Add(&tar.Header{Name: "docs/"}, nil),
		w.Add(&tar.Header{Name: "docs/a.txt", Modified: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, []byte("alpha")),
		w.Add(&tar.Header{Name: "latest", Type: tar.TypeSymlink, Linkname: "docs/a.txt"}, nil),
		w.Close())
	if err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func ExampleNewReader() {
	r := tar.NewReader(bytes.NewReader(archive()))
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%v %d %q %q\n", e.Mode(), e.Size, e.Name, e.Linkname)
	}
	// Output:
	// drwxr-xr-x 0 "docs/" ""
	// -rw-r--r-- 5 "docs/a.txt" ""
	// Lrwxrwxrwx 0 "latest" "docs/a.txt"
}

func ExampleReader_Next() {
	r := tar.OpenBytes(archive())
	for {
		e, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		if e.IsDir() {
			continue
		}
		rc, err := e.Open()
		if err != nil {
			log.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		if err != nil {
			log.Fatal(err)
		}
		rc.Close()
		fmt.Printf("%s: %q\n", e.Name, data)
	}
	// Output:
	// docs/a.txt: "alpha"
	// latest: ""
}

func ExampleEntry_Append() {
	r := tar.OpenBytes(archive())
	var files []*tar.Entry
	for e, err := range r.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		files = append(files, e)
	}
	// The source can seek, so entries can be read in any order.
	data, err := files[1].Append(nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", data)
	// Output: alpha
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "tar")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.tar")
	if err := os.WriteFile(path, archive(), 0o600); err != nil {
		log.Fatal(err)
	}

	r, err := tar.OpenFile(path)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	e, err := r.Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Name)
	// Output: docs/
}

func ExampleWriter_Create() {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	// The size goes in front of the content, so it must be known here.
	e, err := w.Create(&tar.Header{Name: "hello.txt", Size: 12, UnixMode: 0o600})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(e, "hello, world"); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(b.Len())
	// Output: 10240
}

func ExampleWithFormat() {
	w := tar.NewWriter(io.Discard, tar.WithFormat(tar.FormatUSTAR), tar.WithRecordSize(512))
	err := w.Add(&tar.Header{Name: "f", UID: 1 << 30}, nil)
	fmt.Println(errors.Is(err, tar.ErrHeader))
	// Output: true
}

func ExampleWithLimits() {
	r := tar.OpenBytes(archive(), tar.WithLimits(tar.Limits{MaxEntries: 1}))
	for _, err := range r.Entries() {
		if errors.Is(err, tar.ErrLimit) {
			fmt.Println(err)
		}
	}
	// Output: tar: MaxEntries exceeded: 2 is over the limit of 1
}

func ExampleWithIgnoreZeros() {
	twice := append(archive(), archive()...)
	n := 0
	for _, err := range tar.OpenBytes(twice, tar.WithIgnoreZeros()).Entries() {
		if err != nil {
			log.Fatal(err)
		}
		n++
	}
	fmt.Println(n)
	// Output: 6
}

func ExampleWithOptionalEnd() {
	cut := archive()[:512] // the first entry's header and nothing else
	_, err := tar.OpenBytes(cut, tar.WithOptionalEnd()).Next()
	fmt.Println(err)
	// Output: <nil>
}

func ExampleProbeBlock() {
	fmt.Println(tar.ProbeBlock(archive()), tar.ProbeBlock(make([]byte, 512)))
	// Output: true false
}

func ExampleProbe() {
	b := archive()
	fmt.Println(tar.Probe(bytes.NewReader(b), int64(len(b))))
	// Output: true
}

func ExampleEntry_Records() {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	h := &tar.Header{Name: "f", PaxRecords: map[string]string{"comment": "from the camera"}}
	if err := errors.Join(w.Add(h, nil), w.Close()); err != nil {
		log.Fatal(err)
	}
	e, err := tar.OpenBytes(b.Bytes()).Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Format, e.Records()["comment"])
	// Output: pax from the camera
}

func ExampleEntry_Open_sparse() {
	// A sparse file of 1 MiB with five bytes of data, as GNU tar stores it
	// in pax form 0.1. A Writer does not write sparse files, so the record
	// names are put in afterwards.
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	h := &tar.Header{Name: "disk.img", PaxRecords: map[string]string{
		"GNU_sparse.size": "1048576", "GNU_sparse.map": "4096,5"}}
	if err := errors.Join(w.Add(h, []byte("hello")), w.Close()); err != nil {
		log.Fatal(err)
	}
	archive := bytes.ReplaceAll(b.Bytes(), []byte("GNU_sparse"), []byte("GNU.sparse"))

	e, err := tar.OpenBytes(archive).Next()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Sparse, e.Size, e.StoredSize, e.SparseRegions)
	rc, err := e.Open()
	if err != nil {
		log.Fatal(err)
	}
	defer rc.Close()
	// Over a source that can seek, so can the content.
	if _, err := rc.(io.Seeker).Seek(4094, io.SeekStart); err != nil {
		log.Fatal(err)
	}
	data := make([]byte, 9)
	if _, err := io.ReadFull(rc, data); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%q\n", data)
	// Output:
	// pax-0.1 1048576 5 [{4096 5}]
	// "\x00\x00hello\x00\x00"
}

func ExampleWithMaxSparseRegions() {
	// The bounds on what is particular to tar: the extended headers of one
	// entry, the global records and the regions of a sparse file.
	r := tar.OpenBytes(archive(),
		tar.WithMaxExtendedHeaderSize(64<<10),
		tar.WithMaxGlobalHeaderSize(4<<10),
		tar.WithMaxSparseRegions(1000))
	e, err := r.Next()
	fmt.Println(e.Name, err)
	// Output: docs/ <nil>
}
