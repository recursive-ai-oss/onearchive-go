package onearchive_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing/fstest"
	"time"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
)

// archive builds a small tar for the examples.
func archive(names ...string) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range names {
		if err := w.Add(&tar.Header{Name: name}, []byte("hello")); err != nil {
			log.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// temp makes a directory holding an archive, and returns both paths.
func temp(data []byte) (dir, path string) {
	dir, err := os.MkdirTemp("", "onearchive")
	if err != nil {
		log.Fatal(err)
	}
	path = filepath.Join(dir, "a.tar")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		log.Fatal(err)
	}
	return dir, path
}

func ExampleExtract() {
	dir, path := temp(archive("docs/a.txt", "b.txt"))
	defer os.RemoveAll(dir)

	res, err := onearchive.Extract(path, filepath.Join(dir, "out"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Extracted, res.Bytes)
	// Output: 2 10
}

func ExampleExtractContext() {
	dir, path := temp(archive("a.txt"))
	defer os.RemoveAll(dir)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := onearchive.ExtractContext(ctx, path, filepath.Join(dir, "out"))
	fmt.Println(err)
	// Output: context canceled
}

func ExampleOpen() {
	dir, path := temp(archive("docs/a.txt"))
	defer os.RemoveAll(dir)

	a, err := onearchive.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	fmt.Println(a.Format(), a.Compression())
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		rc, err := e.Open()
		if err != nil {
			log.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s %v %d %q\n", e.Name, e.Type, e.Size, data)
	}
	// Output:
	// tar none
	// docs/a.txt file 5 "hello"
}

func ExampleNewStreamReader() {
	a, err := onearchive.NewStreamReader(bytes.NewBuffer(archive("a", "b")))
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name)
	}
	// Output:
	// a
	// b
}

func ExampleUnsafePathError() {
	dir, path := temp(archive("../escape"))
	defer os.RemoveAll(dir)

	_, err := onearchive.Extract(path, filepath.Join(dir, "out"))
	var unsafe *onearchive.UnsafePathError
	if errors.As(err, &unsafe) {
		fmt.Println(unsafe.Rule, unsafe.Entry)
	}
	// Output: path-traversal ../escape
}

func ExampleWithSanitizedPaths() {
	dir, path := temp(archive("../escape"))
	defer os.RemoveAll(dir)

	out := filepath.Join(dir, "out")
	if _, err := onearchive.Extract(path, out, onearchive.WithSanitizedPaths()); err != nil {
		log.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(out, "escape"))
	fmt.Println(err)
	// Output: <nil>
}

func ExampleWithFilter() {
	dir, path := temp(archive("keep", "drop"))
	defer os.RemoveAll(dir)

	res, err := onearchive.Extract(path, filepath.Join(dir, "out"),
		onearchive.WithFilter(func(e *onearchive.Entry) bool { return e.Name == "keep" }))
	fmt.Println(res.Extracted, res.Skipped, err)
	// Output: 1 1 <nil>
}

func ExampleWithExisting() {
	dir, path := temp(archive("f", "f"))
	defer os.RemoveAll(dir)

	res, err := onearchive.Extract(path, filepath.Join(dir, "out"), onearchive.WithExisting(onearchive.ExistingSkip))
	fmt.Println(res.Extracted, res.Skipped, err)
	// Output: 1 1 <nil>
}

func ExampleWithLimits() {
	a, err := onearchive.OpenBytes(archive("a"), onearchive.WithLimits(onearchive.Limits{MaxTotalSize: 1}))
	if err != nil {
		log.Fatal(err)
	}
	// Sizes are checked as entries are read.
	for _, err := range a.Entries() {
		fmt.Println(errors.Is(err, onearchive.ErrLimit))
	}
	// Output: true
}

// The remaining options loosen or narrow what extraction does.
func ExampleArchive_Extract() {
	dir, path := temp(archive("a"))
	defer os.RemoveAll(dir)

	a, err := onearchive.Open(path, onearchive.WithFileName("a.tar"))
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	res, err := a.Extract(filepath.Join(dir, "out"),
		onearchive.WithSymlinks(onearchive.LinkSkip),
		onearchive.WithSkipHardLinks(),
		onearchive.WithSkipSpecialFiles(),
		onearchive.WithWriteThroughSymlinks(),
		onearchive.WithSpecialModeBits(),
		onearchive.WithoutPermissions(),
		onearchive.WithoutTimes())
	fmt.Println(res.Extracted, err)
	// Output: 1 <nil>
}

func ExampleNewReader() {
	r := bytes.NewReader(archive("a"))
	a, err := onearchive.NewReader(r, r.Size())
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		// Sys gives what only the format has.
		fmt.Println(e.Name, e.Sys().(*tar.Entry).Format)
	}
	// Output: a ustar
}

// A zip cut short, its directory lost with the end: what is left is restored,
// and the result says that something is wrong.
func ExampleArchive_Damage() {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := errors.Join(w.Add(&zip.Header{Name: "a"}, []byte("first")),
		w.Add(&zip.Header{Name: "b"}, []byte("second")), w.Close()); err != nil {
		log.Fatal(err)
	}
	cut := b.Bytes()[:bytes.LastIndex(b.Bytes(), []byte("PK\x03\x04"))]
	dir, err := os.MkdirTemp("", "onearchive")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	a, err := onearchive.OpenBytes(cut, onearchive.WithRecovery())
	if err != nil {
		log.Fatal(err)
	}
	res, err := a.Extract(dir)
	fmt.Println(res.Extracted, res.Damaged, err)
	for _, d := range res.Damage {
		fmt.Println(d.Kind)
	}
	// Output:
	// 1 0 <nil>
	// directory
	// truncated
}

// Recovery reads what it can of a damaged compound file.
func ExampleWithRecovery() {
	var b bytes.Buffer
	w := cfb.NewWriter(&b)
	if err := errors.Join(w.Root().Add("stream", []byte("hello")), w.Close()); err != nil {
		log.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "onearchive")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	a, err := onearchive.OpenBytes(b.Bytes(), onearchive.WithRecovery())
	if err != nil {
		log.Fatal(err)
	}
	res, err := a.Extract(dir, onearchive.WithDamagedEntries(onearchive.DamagedSkip))
	fmt.Println(a.Format(), res.Extracted, res.Damaged, err)
	// Output: cfb 1 0 <nil>
}

func ExampleCreate() {
	dir, _ := temp(nil)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "notes.tar.gz")

	w, err := onearchive.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer w.Discard()
	if err := w.Add(&onearchive.Entry{Name: "hello.txt"}, []byte("hello")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(w.Format(), w.Compression())
	// Output: tar gzip
}

func ExampleNewWriter() {
	var out bytes.Buffer
	w, err := onearchive.NewWriter(&out, onearchive.WithFormat(onearchive.FormatZip), onearchive.WithComment("notes"))
	if err != nil {
		log.Fatal(err)
	}
	if err := w.AddFrom(&onearchive.Entry{Name: "a.txt"}, strings.NewReader("content")); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(onearchive.Detect(out.Bytes()))
	// Output: zip none
}

// files builds an archive with add and lists what is in it.
func files(add func(*onearchive.Writer) error, opts ...onearchive.CreateOption) {
	var out bytes.Buffer
	w, err := onearchive.NewWriter(&out, opts...)
	if err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(add(w), w.Close()); err != nil {
		log.Fatal(err)
	}
	a, err := onearchive.OpenBytes(out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name, e.Type, e.Mode.Perm())
	}
}

func ExampleWriter_AddFS() {
	fsys := fstest.MapFS{"docs/a.txt": {Data: []byte("a"), Mode: 0o600}}
	files(func(w *onearchive.Writer) error { return w.AddFS(fsys) })
	// Output:
	// docs directory -r-xr-xr-x
	// docs/a.txt file -rw-------
}

func ExampleWriter_AddPath() {
	dir, path := temp([]byte("a file"))
	defer os.RemoveAll(dir)
	files(func(w *onearchive.Writer) error { return w.AddPath(path, "kept/as.txt") },
		onearchive.WithNormalized(time.Time{}))
	// Output: kept/as.txt file -rw-r--r--
}

func ExampleWithNormalized() {
	files(func(w *onearchive.Writer) error {
		return errors.Join(w.Add(&onearchive.Entry{Name: "b", Mode: 0o700}, nil), w.Add(&onearchive.Entry{Name: "a"}, nil))
	}, onearchive.WithNormalized(time.Time{}))
	// Output:
	// a file -rw-r--r--
	// b file -rwxr-xr-x
}

func ExampleWithCompression() {
	files(func(w *onearchive.Writer) error { return w.Add(&onearchive.Entry{Name: "a"}, nil) },
		onearchive.WithFormat(onearchive.FormatCpio), onearchive.WithCompression(onearchive.LZ4),
		onearchive.WithLevel(9))
	// Output: a file -rw-r--r--
}

func ExampleDetectName() {
	fmt.Println(onearchive.DetectName("backup.tar.bz2"))
	fmt.Println(onearchive.DetectName("report.csv.gz"))
	// Output:
	// tar bzip2
	// single gzip
}

// Each format's own reader and writer options pass through, here those of ISO
// 9660; WithTarReaderOptions, WithZipWriterOptions and the others work alike.
func ExampleWithISOWriterOptions() {
	files(func(w *onearchive.Writer) error { return w.Add(&onearchive.Entry{Name: "Notes.txt"}, nil) },
		onearchive.WithFormat(onearchive.FormatISO),
		onearchive.WithISOWriterOptions(iso9660.WithVolume(iso9660.Volume{VolumeID: "BACKUP"})))
	// Output: Notes.txt file -rw-r--r--
}

func ExampleWithISOReaderOptions() {
	var image bytes.Buffer
	w, err := onearchive.NewWriter(&image, onearchive.WithFormat(onearchive.FormatISO))
	if err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(w.Add(&onearchive.Entry{Name: "Notes.txt"}, nil), w.Close()); err != nil {
		log.Fatal(err)
	}
	// The plain ISO 9660 names, as a system without the extensions sees them.
	a, err := onearchive.OpenBytes(image.Bytes(),
		onearchive.WithISOReaderOptions(iso9660.WithoutRockRidge(), iso9660.WithTree(iso9660.TreePrimary)))
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Name)
	}
	// Output: NOTES.TXT
}
