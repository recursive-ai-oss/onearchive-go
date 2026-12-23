// Command corpus fetches the Silesia corpus into a folder and builds
// silesia.tar from it, the same bytes on every machine. It prints the tar's
// path.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	zipURL = "https://sun.aei.polsl.pl/~sdeor/corpus/silesia.zip"
	zipSum = "0626e25f45c0ffb5dc801f13b7c82a3b75743ba07e3a71835a41e3d9f63c77af"
	tarSum = "cd36851584678448c9284b6f84f68f1da838dde86ac9551ef310a74bcad662ac"
)

func main() {
	dir := flag.String("dir", ".", "folder for the corpus")
	flag.Parse()
	path, err := fetch(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "corpus:", err)
		os.Exit(1)
	}
	fmt.Println(path)
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// read returns the file if it exists with the expected SHA-256.
func read(path, want string) ([]byte, bool) {
	b, err := os.ReadFile(path)
	return b, err == nil && sum(b) == want
}

func write(path string, b []byte) error {
	if err := os.WriteFile(path+".part", b, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

func fetch(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tarPath := filepath.Join(dir, "silesia.tar")
	if _, ok := read(tarPath, tarSum); ok {
		return tarPath, nil
	}
	zipPath := filepath.Join(dir, "silesia.zip")
	z, ok := read(zipPath, zipSum)
	if !ok {
		var err error
		if z, err = download(); err != nil {
			return "", err
		}
		if got := sum(z); got != zipSum {
			return "", fmt.Errorf("%s: SHA-256 %s, want %s", zipURL, got, zipSum)
		}
		if err := write(zipPath, z); err != nil {
			return "", err
		}
	}
	t, err := build(z)
	if err != nil {
		return "", err
	}
	if got := sum(t); got != tarSum {
		return "", fmt.Errorf("silesia.tar: SHA-256 %s, want %s", got, tarSum)
	}
	return tarPath, write(tarPath, t)
}

func download() ([]byte, error) {
	client := http.Client{Timeout: 15 * time.Minute}
	res, err := client.Get(zipURL)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", zipURL, res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, 100<<20))
}

// build makes a ustar archive of the zip's files sorted by name, with owner,
// group and time zeroed.
func build(z []byte) ([]byte, error) {
	r, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		return nil, err
	}
	files := slices.Clone(r.File)
	slices.SortFunc(files, func(a, b *zip.File) int { return strings.Compare(a.Name, b.Name) })
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, f := range files {
		h := &tar.Header{Name: f.Name, Mode: 0o644, Size: int64(f.UncompressedSize64), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
		if err := w.WriteHeader(h); err != nil {
			return nil, err
		}
		c, err := f.Open()
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(w, c)
		c.Close()
		if err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
