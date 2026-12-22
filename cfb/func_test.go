package cfb_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"slices"
	"strings"
	"testing"

	"recursiveai.org/go/onearchive/cfb"
)

// A large stream is hashed as it is produced, and a small stream added after it
// holds the hash: one pass over the content.
func ExampleStorageWriter_AddFunc() {
	const size = 1 << 20
	var file bytes.Buffer
	w := cfb.NewWriter(&file)
	h := sha256.New()
	err := w.Root().AddFunc("EncryptedPackage", size, func(out io.Writer) error {
		block := make([]byte, 4096)
		for range size / len(block) {
			// A real program would encrypt the next block here.
			if _, err := io.MultiWriter(out, h).Write(block); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
	err = w.Root().AddFunc("EncryptionInfo", sha256.Size, func(out io.Writer) error {
		_, err := out.Write(h.Sum(nil))
		return err
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	r, err := cfb.OpenBytes(file.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	var got [2][]byte
	for i, name := range []string{"EncryptedPackage", "EncryptionInfo"} {
		e, ok := r.Root().Child(name)
		if !ok {
			log.Fatal(name, " is missing")
		}
		if got[i], err = e.Append(nil); err != nil {
			log.Fatal(err)
		}
	}
	sum := sha256.Sum256(got[0])
	fmt.Println(len(got[0]), bytes.Equal(sum[:], got[1]))
	// Output: 1048576 true
}

// content is n bytes that differ by seed and position.
func content(seed, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(seed*31 + i + i>>8)
	}
	return b
}

func give(b []byte) func(io.Writer) error {
	return func(w io.Writer) error {
		// Uneven pieces, to cross sector boundaries.
		for c := range slices.Chunk(b, 1000) {
			if _, err := w.Write(c); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestAddFunc(t *testing.T) {
	sizes := []int{5000, 100, 0, 4095, 4096, 4097, 64, 70_000}
	paths := []string{"z", "a/b/small", "empty", "a/under", "at", "a/b/over", "block", "a/big"}
	for _, version := range []int{3, 4} {
		var ran []int
		var file bytes.Buffer
		w := cfb.NewWriter(&file, cfb.WithVersion(version))
		// Ordinary streams of both kinds beside them.
		if err := w.Root().Add("plain small", content(100, 200)); err != nil {
			t.Fatal(err)
		}
		if err := w.Root().AddReaderAt("plain large", bytes.NewReader(content(101, 9000)), 9000); err != nil {
			t.Fatal(err)
		}
		for i, path := range paths {
			dir, name := splitPath(path)
			s, err := w.Root().At(dir...)
			if err != nil {
				t.Fatal(err)
			}
			err = s.AddFunc(name, int64(sizes[i]), func(out io.Writer) error {
				ran = append(ran, i)
				return give(content(i, sizes[i]))(out)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(ran) != 0 {
			t.Fatal("run before Close")
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ran, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
			t.Fatal("order", ran)
		}
		if name := os.Getenv("CFB_SAMPLE"); name != "" {
			if err := os.WriteFile(fmt.Sprintf("%s-v%d", name, version), file.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		r := open(t, file.Bytes())
		check := func(path string, want []byte) {
			e, err := r.Root().Lookup(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.Append(nil)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("v%d %s: %d bytes, %v", version, path, len(got), err)
			}
		}
		for i, path := range paths {
			check(path, content(i, sizes[i]))
		}
		check("plain small", content(100, 200))
		check("plain large", content(101, 9000))
	}
}

func TestAddFuncFailures(t *testing.T) {
	boom := errors.New("boom")
	for _, size := range []int{100, 5000} {
		for _, tc := range []struct {
			name string
			fn   func(io.Writer) error
			want error
		}{
			{"short", give(make([]byte, size-1)), io.ErrUnexpectedEOF},
			{"long", give(make([]byte, size+1)), cfb.ErrWriteTooLong},
			{"long, ignored", func(w io.Writer) error { w.Write(make([]byte, size+1)); return nil }, cfb.ErrWriteTooLong},
			{"error", func(io.Writer) error { return boom }, boom},
		} {
			w := cfb.NewWriter(io.Discard)
			later := false
			if err := w.Root().AddFunc("s", int64(size), tc.fn); err != nil {
				t.Fatal(err)
			}
			if err := w.Root().AddFunc("t", 0, func(io.Writer) error { later = true; return nil }); err != nil {
				t.Fatal(err)
			}
			err := w.Close()
			if !errors.Is(err, tc.want) || later || w.Close() != err {
				t.Errorf("%s of %d: %v, later run %v", tc.name, size, err, later)
			}
		}

		// Cancellation reaches the function through Write.
		ctx, cancel := context.WithCancel(context.Background())
		var inside error
		w := cfb.NewWriter(io.Discard)
		if err := w.Root().AddFunc("s", int64(size), func(out io.Writer) error {
			cancel()
			_, inside = out.Write(make([]byte, size))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.CloseContext(ctx); !errors.Is(err, context.Canceled) || inside != context.Canceled {
			t.Error("cancel:", err, inside)
		}
	}
}

func TestAddFuncReentryAndPanic(t *testing.T) {
	w := cfb.NewWriter(io.Discard)
	var kept io.Writer
	if err := w.Root().AddFunc("s", 0, func(out io.Writer) error {
		kept = out
		if err := w.Root().Add("t", nil); !errors.Is(err, fs.ErrClosed) {
			t.Error("Add:", err)
		}
		if err := w.Close(); !errors.Is(err, fs.ErrClosed) {
			t.Error("Close:", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := kept.Write([]byte{1}); !errors.Is(err, fs.ErrClosed) {
		t.Error("kept writer:", err)
	}

	w = cfb.NewWriter(io.Discard)
	if err := w.Root().AddFunc("s", 1, func(io.Writer) error { panic("x") }); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic swallowed")
			}
		}()
		w.Close()
	}()
	if w.Close() == nil {
		t.Error("Close after a panic succeeded")
	}
}

func TestAddFuncRefused(t *testing.T) {
	nop := func(io.Writer) error { return nil }
	s := cfb.NewWriter(io.Discard, cfb.WithMaxBufferedBytes(100)).Root()
	if err := s.AddFunc("a", -1, nop); !errors.Is(err, fs.ErrInvalid) {
		t.Error(err)
	}
	if err := s.AddFunc("a", 1, nil); !errors.Is(err, fs.ErrInvalid) {
		t.Error(err)
	}
	if err := s.AddFunc("a", 101, nop); !errors.Is(err, cfb.ErrLimit) {
		t.Error(err)
	}
	// A large stream is not held, so the bound does not apply.
	if err := s.AddFunc("a", 1<<20, nop); err != nil {
		t.Error(err)
	}
}

// Each function has returned before the next starts, so one can use what an
// earlier one computed, whatever the sizes of the two.
func TestAddFuncDependency(t *testing.T) {
	for _, size := range []int{0, 100, 4095, 4096, 10_000} {
		var file bytes.Buffer
		w := cfb.NewWriter(&file)
		var sum [sha256.Size]byte
		done := false
		if err := w.Root().AddFunc("EncryptedPackage", int64(size), func(out io.Writer) error {
			h := sha256.New()
			err := give(content(1, size))(io.MultiWriter(out, h))
			h.Sum(sum[:0])
			done = true
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.Root().AddFunc("EncryptionInfo", sha256.Size, func(out io.Writer) error {
			if !done {
				return errors.New("started before the package was finished")
			}
			_, err := out.Write(sum[:])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(size, err)
		}
		e, ok := open(t, file.Bytes()).Root().Child("EncryptionInfo")
		if !ok {
			t.Fatal("no EncryptionInfo")
		}
		want := sha256.Sum256(content(1, size))
		if got, err := e.Append(nil); err != nil || !bytes.Equal(got, want[:]) {
			t.Errorf("package of %d bytes: %x, %v", size, got, err)
		}
	}
}

func splitPath(p string) ([]string, string) {
	parts := strings.Split(p, "/")
	return parts[:len(parts)-1], parts[len(parts)-1]
}
