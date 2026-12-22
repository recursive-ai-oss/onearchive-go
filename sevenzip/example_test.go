package sevenzip_test

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/sevenzip"
)

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func example(opts ...sevenzip.WriterOption) []byte {
	var out bytes.Buffer
	w := sevenzip.NewWriter(&out, opts...)
	must(w.Add(&sevenzip.Header{Name: "docs", Type: sevenzip.TypeDir}, nil))
	must(w.Add(&sevenzip.Header{Name: "docs/a.txt"}, []byte("alpha")))
	must(w.Add(&sevenzip.Header{Name: "docs/b.txt"}, []byte("beta")))
	must(w.Close())
	return out.Bytes()
}

func list(r *sevenzip.Reader) {
	for e, err := range r.Entries() {
		must(err)
		content, err := e.Append(nil)
		must(err)
		fmt.Printf("%s %s %q\n", e.Type, e.Name, content)
	}
}

func ExampleNewWriter() {
	r, err := sevenzip.OpenBytes(example())
	must(err)
	list(r)
	// Output:
	// directory docs ""
	// file docs/a.txt "alpha"
	// file docs/b.txt "beta"
}

func ExampleWriter_Create() {
	var out bytes.Buffer
	w := sevenzip.NewWriter(&out)
	f, err := w.Create(&sevenzip.Header{Name: "big.txt", Size: 12})
	must(err)
	_, err = io.WriteString(f, "hello, ")
	must(err)
	_, err = io.WriteString(f, "world")
	must(err)
	must(w.Close())

	r, err := sevenzip.OpenBytes(out.Bytes())
	must(err)
	list(r)
	// Output: file big.txt "hello, world"
}

func ExampleWriter_AddFrom() {
	var out bytes.Buffer
	w := sevenzip.NewWriter(&out)
	must(w.AddFrom(&sevenzip.Header{Name: "a", Size: 3}, strings.NewReader("abc")))
	must(w.AddFrom(&sevenzip.Header{Name: "l", Type: sevenzip.TypeSymlink, Linkname: "a"}, nil))
	must(w.Close())

	r, err := sevenzip.OpenBytes(out.Bytes())
	must(err)
	for e := range r.Entries() {
		fmt.Printf("%s %v %d %q\n", e.Name, e.Mode(), e.Size, e.Linkname)
	}
	// Output:
	// a ---------- 3 ""
	// l Lrwxrwxrwx 1 "a"
}

func ExampleOpenFile() {
	dir, err := os.MkdirTemp("", "7z")
	must(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.7z")
	must(os.WriteFile(path, example(), 0o644))

	r, err := sevenzip.OpenFile(path)
	must(err)
	defer r.Close()
	major, minor := r.Version()
	fmt.Println(major, minor, r.HeaderEncoded())
	// Output: 0 4 true
}

func ExampleProbe() {
	b := example()
	fmt.Println(sevenzip.Probe(bytes.NewReader(b), int64(len(b))))
	// Output: true
}

func ExampleEntry_Open() {
	r, err := sevenzip.OpenBytes(example())
	must(err)
	for e := range r.Entries() {
		if e.Name != "docs/b.txt" {
			continue
		}
		rc, err := e.Open()
		must(err)
		defer rc.Close()
		// The content can be sought, at the price of decoding up to there.
		_, err = rc.(io.Seeker).Seek(2, io.SeekStart)
		must(err)
		rest, err := io.ReadAll(rc)
		must(err)
		fmt.Printf("%s\n", rest)
	}
	// Output: ta
}

func ExampleWithEncryption() {
	b := example(sevenzip.WithEncryption("correct horse"))
	_, err := sevenzip.OpenBytes(b)
	fmt.Println(err)
	r, err := sevenzip.OpenBytes(b, sevenzip.WithPassword("correct horse"))
	must(err)
	list(r)
	// Output:
	// 7z: password required
	// directory docs ""
	// file docs/a.txt "alpha"
	// file docs/b.txt "beta"
}

func ExampleWithMethod() {
	for _, m := range []sevenzip.Method{sevenzip.LZMA2, sevenzip.PPMd, sevenzip.Deflate} {
		r, err := sevenzip.OpenBytes(example(sevenzip.WithMethod(m), sevenzip.WithLevel(9)))
		must(err)
		fmt.Println(r.Folders()[0].Coders[0].Method)
	}
	// Output:
	// LZMA2
	// PPMd
	// Deflate
}

// By default files share a folder, compressed as one stream.
func ExampleWithoutSolid() {
	solid, err := sevenzip.OpenBytes(example())
	must(err)
	apart, err := sevenzip.OpenBytes(example(sevenzip.WithoutSolid()))
	must(err)
	fmt.Println(len(solid.Folders()), len(apart.Folders()))
	// Output: 1 2
}

func ExampleWithFilter() {
	r, err := sevenzip.OpenBytes(example(sevenzip.WithFilter(sevenzip.FilterDelta), sevenzip.WithDeltaDistance(4)))
	must(err)
	for _, c := range r.Folders()[0].Coders {
		fmt.Println(c.Method)
	}
	// Output:
	// LZMA2
	// Delta
}

func ExampleWithLZMA() {
	b := example(sevenzip.WithLZMA(9, lzma.WithExtreme(), lzma.WithDictionarySize(1<<20)))
	r, err := sevenzip.OpenBytes(b)
	must(err)
	list(r)
	// Output:
	// directory docs ""
	// file docs/a.txt "alpha"
	// file docs/b.txt "beta"
}

func ExampleWithLimits() {
	_, err := sevenzip.OpenBytes(example(), sevenzip.WithLimits(sevenzip.Limits{MaxEntries: 2}))
	fmt.Println(err)
	// Output: 7z: MaxEntries exceeded: 3 is over the limit of 2
}
