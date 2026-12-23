package zip_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"testing"

	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/zip"
)

var methodsWritten = []zip.Method{zip.Store, zip.Deflate, zip.Deflate64, zip.BZip2, zip.LZMA, zip.Zstd, zip.XZ, zip.PPMd}

func samples() map[string][]byte {
	random := make([]byte, 70_000)
	for i, sum := 0, [32]byte{}; i < len(random); i += 32 {
		sum = sha256.Sum256(sum[:])
		copy(random[i:], sum[:])
	}
	var text []byte
	// Past the windows of Deflate and Deflate64 and the pieces data is encrypted
	// in. The codecs' own tests cover their larger blocks.
	for i := 0; len(text) < 200_000; i++ {
		text = fmt.Appendf(text, "line %d of the text, %d\n", i, i*i%977)
	}
	return map[string][]byte{"empty": nil, "one": []byte("x"), "random": random, "text": text}
}

var names = []string{"empty", "one", "random", "text"}

func chunked(w io.Writer, data []byte, n int) error {
	for len(data) > 0 {
		k := min(n, len(data))
		if _, err := w.Write(data[:k]); err != nil {
			return err
		}
		data = data[k:]
	}
	return nil
}

// archive writes every content with Add and with Create, sizes declared or not.
func fill(t testing.TB, m zip.Method, chunk int, out io.Writer, opts ...zip.WriterOption) {
	t.Helper()
	c := samples()
	w := zip.NewWriter(out, opts...)
	for _, name := range names {
		data := c[name]
		if err := w.Add(&zip.Header{Name: "add/" + name, Method: m}, data); err != nil {
			t.Fatal(err)
		}
		for _, declared := range []int{0, len(data)} {
			dst, err := w.Create(&zip.Header{Name: fmt.Sprintf("create%d/%s", declared, name), Method: m, Size: int64(declared)})
			if err != nil {
				t.Fatal(err)
			}
			if err := chunked(dst, data, chunk); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func checkAll(t *testing.T, b []byte, opts ...zip.ReaderOption) {
	t.Helper()
	c := samples()
	r, err := zip.OpenBytes(b, opts...)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		n++
		want := c[e.Name[bytes.IndexByte([]byte(e.Name), '/')+1:]]
		got, err := e.Append(nil)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal(e.Name, len(got), err)
		}
		rc, err := e.Open()
		if err != nil {
			t.Fatal(e.Name, err)
		}
		got, err = io.ReadAll(rc)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal(e.Name, len(got), err)
		}
		rc.Close()
	}
	if n != 3*len(names) {
		t.Fatal(n, "entries")
	}
}

// forward reads an archive whose entries' ends can be found forward.
func forward(t *testing.T, b []byte, opts ...zip.ReaderOption) {
	t.Helper()
	c := samples()
	for _, read := range []bool{true, false} {
		s := zip.NewStreamReader(struct{ io.Reader }{bytes.NewReader(b)}, opts...)
		n := 0
		for {
			h, err := s.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(n, err)
			}
			n++
			if read {
				got, err := io.ReadAll(s)
				if err != nil || !bytes.Equal(got, c[h.Name[bytes.IndexByte([]byte(h.Name), '/')+1:]]) {
					t.Fatal(h.Name, len(got), err)
				}
			}
		}
		if n != 3*len(names) || len(s.Damage()) != 0 {
			t.Fatal(n, "entries", s.Damage())
		}
	}
}

func TestMethods(t *testing.T) {
	for _, m := range methodsWritten {
		t.Run(m.String(), func(t *testing.T) {
			var stream, again bytes.Buffer
			fill(t, m, 1<<20, &stream)
			prev := runtime.GOMAXPROCS(1)
			fill(t, m, 4093, &again)
			runtime.GOMAXPROCS(prev)
			if !bytes.Equal(stream.Bytes(), again.Bytes()) {
				t.Fatal("output depends on chunking or GOMAXPROCS")
			}
			checkAll(t, stream.Bytes())
			// Every entry Create made has a descriptor, so this finds the end of
			// each compressed stream.
			if m != zip.Store {
				forward(t, stream.Bytes())
				forward(t, stream.Bytes(), zip.WithRecovery())
			}
		})
	}
}

func TestMethodLimits(t *testing.T) {
	for _, m := range []zip.Method{zip.LZMA, zip.Zstd, zip.XZ, zip.PPMd} {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		if err := w.Add(&zip.Header{Name: "a", Method: m}, samples()["text"]); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		e := entries(t, open(t, b.Bytes(), zip.WithLimits(zip.Limits{MaxWindowSize: 1024, MaxMemory: 1024})))[0]
		if _, err := e.Append(nil); !errors.Is(err, zip.ErrLimit) {
			t.Error(m, err)
		}
	}
}

// With no limits set, an entry may declare the dictionary that the lzma and
// xz packages accept (lzma.DefaultMaxDictionarySize).
func TestDefaultDictionaryLimit(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := w.Add(&zip.Header{Name: "a", Method: zip.LZMA}, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// APPNOTE 5.8.8: two bytes of version, two of size, then the properties
	// byte and the dictionary size.
	at := bytes.Index(b.Bytes(), []byte{9, 20, 5, 0, 0x5d}) + 5
	for size, ok := range map[uint32]bool{128 << 20: true, 128<<20 + 1: false} {
		binary.LittleEndian.PutUint32(b.Bytes()[at:], size)
		got, err := entries(t, open(t, b.Bytes()))[0].Append(nil)
		if ok && (err != nil || string(got) != "hello") || !ok && !errors.Is(err, zip.ErrLimit) {
			t.Errorf("%d: %q, %v", size, got, err)
		}
	}
}

func TestPPMdParameters(t *testing.T) {
	for _, p := range []ppmd.Params{{Order: 1}, {Order: 17}, {Memory: 257 << 20}, {Memory: 1000}} {
		w := zip.NewWriter(io.Discard, zip.WithPPMd(p))
		if err := w.Add(&zip.Header{Name: "a", Method: zip.PPMd}, []byte("x")); err == nil {
			t.Error(p, "accepted")
		}
	}
}

const password = "correct horse"

func TestEncrypted(t *testing.T) {
	for _, m := range methodsWritten {
		for i, strength := range []zip.Encryption{zip.AES128, zip.AES192, zip.AES256} {
			if m != zip.Deflate && m != zip.Store && strength != zip.AES256 {
				continue
			}
			version := 1 + i%2
			opts := []zip.WriterOption{zip.WithEncryption(strength, password), zip.WithAEVersion(version)}
			var stream bytes.Buffer
			fill(t, m, 4093, &stream, opts...)
			checkAll(t, stream.Bytes(), zip.WithPassword(password))
			seekable := &memFile{}
			fill(t, m, 1<<20, seekable, opts...)
			checkAll(t, seekable.b, zip.WithPassword(password))
			// Patched headers hold the sizes, which a forward reader needs.
			forward(t, seekable.b, zip.WithPassword(password))

			for _, e := range entries(t, open(t, seekable.b)) {
				if e.Encryption() != strength || e.Compression() != m && e.Size > 0 || e.AEVersion() != version ||
					version == 2 && e.CRC32 != 0 {
					t.Fatal(e.Name, e.Encryption(), e.Compression(), e.AEVersion(), e.CRC32)
				}
				_, err := e.Open()
				var pe *zip.PasswordError
				if !errors.As(err, &pe) || pe.Wrong {
					t.Fatal(err)
				}
			}
			for _, e := range entries(t, open(t, seekable.b, zip.WithPassword("wrong"))) {
				_, err := e.Append(nil)
				var pe *zip.PasswordError
				if !errors.As(err, &pe) || !pe.Wrong {
					t.Fatal(err)
				}
			}

			// Copy keeps the encrypted bytes.
			var copied bytes.Buffer
			w := zip.NewWriter(&copied)
			for _, e := range entries(t, open(t, stream.Bytes())) {
				if err := w.Copy(e); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			checkAll(t, copied.Bytes(), zip.WithPassword(password))
		}
	}
}

// Every changed byte of the data of an encrypted entry is noticed.
func TestTampered(t *testing.T) {
	for _, m := range []zip.Method{zip.Store, zip.Deflate} {
		var b bytes.Buffer
		w := zip.NewWriter(&b, zip.WithEncryption(zip.AES128, password))
		if err := w.Add(&zip.Header{Name: "a", Method: m}, []byte("some content, some content")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		e := entries(t, open(t, b.Bytes()))[0]
		raw, err := e.OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		stored, _ := io.ReadAll(raw)
		at := bytes.Index(b.Bytes(), stored)
		for i := range stored {
			bad := bytes.Clone(b.Bytes())
			bad[at+i] ^= 4
			e := entries(t, open(t, bad, zip.WithPassword(password), zip.WithoutChecksum()))[0]
			_, err := e.Append(nil)
			if err == nil {
				t.Fatal(m, "change at", i, "not noticed")
			}
		}
	}
}

func TestConcurrentEncrypted(t *testing.T) {
	var b bytes.Buffer
	fill(t, zip.Deflate, 1<<20, &b, zip.WithEncryption(zip.AES256, password))
	var wg sync.WaitGroup
	for _, e := range entries(t, open(t, b.Bytes(), zip.WithPassword(password))) {
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got, err := e.AppendContext(context.Background(), nil); err != nil || int64(len(got)) != e.Size {
					t.Error(e.Name, err)
				}
			}()
		}
	}
	wg.Wait()
}

// memFile is seekable output.
type memFile struct {
	b   []byte
	pos int
}

func (f *memFile) Write(p []byte) (int, error) {
	if end := f.pos + len(p); end > len(f.b) {
		f.b = append(f.b, make([]byte, end-len(f.b))...)
	}
	f.pos += copy(f.b[f.pos:], p)
	return len(p), nil
}

func (f *memFile) Seek(off int64, whence int) (int64, error) {
	f.pos = int(off) + [...]int{0, f.pos, len(f.b)}[whence]
	return int64(f.pos), nil
}

// What Add and Create write of a long entry is within the default limits.
func TestLongEntryDefaultLimits(t *testing.T) {
	data := bytes.Repeat(samples()["random"], 125)
	for _, c := range []struct {
		m     zip.Method
		level int
	}{{zip.Zstd, 3}, {zip.Zstd, 20}, {zip.LZMA, 9}, {zip.XZ, 9}} {
		var b bytes.Buffer
		w := zip.NewWriter(&b, zip.WithLevel(c.level))
		if err := w.Add(&zip.Header{Name: "add", Method: c.m}, data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := entries(t, open(t, b.Bytes()))[0].Append(nil)
		if err != nil || !bytes.Equal(got, data) {
			t.Error(c.m, c.level, err)
		}
	}
}
