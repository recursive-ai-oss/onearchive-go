package onearchive

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"

	"recursiveai.org/go/onearchive/sevenzip"
)

func ExampleWithPassword() {
	var b bytes.Buffer
	w, err := NewWriter(&b, WithFormat(FormatSevenZip), WithPassword("secret"))
	if err != nil {
		fmt.Println(err)
		return
	}
	w.Add(&Entry{Name: "a.txt"}, []byte("alpha"))
	w.Close()

	_, err = OpenBytes(b.Bytes())
	fmt.Println(err)
	a, err := OpenBytes(b.Bytes(), WithPassword("secret"))
	if err != nil {
		fmt.Println(err)
		return
	}
	for e, err := range a.Entries() {
		if err != nil {
			fmt.Println(err)
			return
		}
		r, _ := e.Open()
		content, _ := io.ReadAll(r)
		fmt.Printf("%s %s\n", e.Name, content)
	}
	// Output:
	// 7z: password required
	// a.txt alpha
}

func ExampleWithSevenZipWriterOptions() {
	var b bytes.Buffer
	w, err := NewWriter(&b, WithFormat(FormatSevenZip),
		WithSevenZipWriterOptions(sevenzip.WithMethod(sevenzip.PPMd)))
	if err != nil {
		fmt.Println(err)
		return
	}
	w.Add(&Entry{Name: "a.txt"}, []byte("alpha"))
	w.Close()
	a, err := OpenBytes(b.Bytes(), WithSevenZipReaderOptions(sevenzip.WithMaxCodersPerFolder(4)))
	if err != nil {
		fmt.Println(err)
		return
	}
	for e, err := range a.Entries() {
		if err == nil {
			fmt.Println(a.Format(), e.Sys().(*sevenzip.Entry).Name)
		}
	}
	// Output: 7z a.txt
}

// An anti-item marks a deletion in an update archive. It is not an entry here,
// and extracting over an existing file leaves that file alone.
func TestSevenZipAntiItems(t *testing.T) {
	var b bytes.Buffer
	w := sevenzip.NewWriter(&b, sevenzip.WithoutHeaderEncoding())
	if err := w.Add(&sevenzip.Header{Name: "gone"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	archive := markAnti(t, b.Bytes())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gone"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := OpenBytes(archive)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Extract(dir, WithExisting(ExistingOverwrite))
	if err != nil || res.Extracted != 0 {
		t.Fatal(res, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "gone")); err != nil || string(got) != "kept" {
		t.Fatal("the file was touched:", err)
	}
}

// Create writes the file in place, not through memory, and the result opens.
func TestSevenZipCreateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.7z")
	w, err := Create(path, WithPassword("p"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Add(&Entry{Name: "a"}, []byte("alpha")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(path, t.TempDir()); !errors.Is(err, ErrPassword) {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := Extract(path, dir, WithPassword("p")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(got) != "alpha" {
		t.Fatal(string(got), err)
	}
	if _, err := NewWriter(io.Discard, WithPassword("p")); !errors.Is(err, ErrUnsupported) {
		t.Error("a tar took a password:", err)
	}
}

// markAnti adds the anti property to the one empty file of a plain header.
func markAnti(t *testing.T, b []byte) []byte {
	// The empty-file property: ID 0x0F, one byte long, its one bit set.
	at := bytes.Index(b, []byte{0x0F, 1, 0x80})
	if at < 0 {
		t.Fatal("no empty-file property")
	}
	out := append(append(append([]byte{}, b[:at+3]...), 0x10, 1, 0x80), b[at+3:]...)
	le := binary.LittleEndian
	header := out[32+le.Uint64(out[12:]):]
	le.PutUint64(out[20:], uint64(len(header)))
	le.PutUint32(out[28:], crc32.ChecksumIEEE(header))
	le.PutUint32(out[8:], crc32.ChecksumIEEE(out[12:32]))
	return out
}
