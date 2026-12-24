package sevenzip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
)

// faulty fails or panics on one ReadAt, then works again.
type faulty struct {
	r     *bytes.Reader
	err   error
	panic bool
}

func (f *faulty) ReadAt(p []byte, off int64) (int, error) {
	if err := f.err; err != nil {
		f.err = nil
		return 0, err
	}
	if f.panic {
		f.panic = false
		panic("source")
	}
	return f.r.ReadAt(p, off)
}

// entries returns n entries of content drawn from the first symbols byte
// values. A few give compressible data, where damage to the packed bytes is
// damage to the coding; all 256 keep a decoder reading its source as it goes.
func entries(n, size, symbols int) []item {
	rng := rand.New(rand.NewPCG(3, 3))
	items := make([]item, n)
	for i := range items {
		b := make([]byte, size)
		for k := range b {
			b[k] = byte('a' + rng.IntN(symbols))
		}
		items[i] = item{Header{Name: fmt.Sprint("f", i)}, b}
	}
	return items
}

func openFaulty(t *testing.T, b []byte) (*faulty, *Reader) {
	t.Helper()
	source := &faulty{r: bytes.NewReader(b)}
	r, err := NewReader(source, int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return source, r
}

func sound(t *testing.T, what string, e *Entry, want []byte) {
	t.Helper()
	if got, err := e.Append(nil); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s: entry %d: %d bytes, %v", what, e.Index, len(got), err)
	}
}

// A decoder that met a context's error from the source is dead; no later read
// may get it.
func TestReadAfterSourceTimeout(t *testing.T) {
	items := entries(3, 100_000, 256)
	for _, m := range []Method{LZMA, LZMA2, Deflate, Zstd, PPMd, Copy} {
		b := build(t, items, WithMethod(m), WithoutHeaderEncoding())
		source, r := openFaulty(t, b)
		rc, err := r.entries[0].Open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(rc, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
		source.err = context.DeadlineExceeded
		// Some decoders have read all they need by now.
		if _, err := io.Copy(io.Discard, rc); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Error(m, err)
		}
		rc.Close()
		source.err = nil
		sound(t, m.String(), r.entries[1], items[1].data)
		sound(t, m.String(), r.entries[2], items[2].data)

		// The same while passing over the content before an entry, and the
		// same reader goes on.
		source, r = openFaulty(t, b)
		rc, err = r.entries[1].Open()
		if err != nil {
			t.Fatal(err)
		}
		source.err = context.Canceled
		if _, err := rc.Read(make([]byte, 100)); !errors.Is(err, context.Canceled) {
			t.Error(m, err)
		}
		if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, items[1].data) {
			t.Errorf("%v: reading on: %d bytes, %v", m, len(got), err)
		}
		rc.Close()
	}
}

// After a panic in the source, Close must not hand the decoder to the next
// entry.
func TestReadAfterSourcePanic(t *testing.T) {
	items := entries(3, 100_000, 256)
	for _, m := range []Method{LZMA2, PPMd, Copy} {
		b := build(t, items, WithMethod(m), WithoutHeaderEncoding())
		for _, before := range []int{1, 20_000} {
			source, r := openFaulty(t, b)
			panicked := false
			func() {
				defer func() { panicked = recover() != nil }()
				rc, err := r.entries[0].Open()
				if err != nil {
					t.Fatal(err)
				}
				defer rc.Close()
				if _, err := io.ReadFull(rc, make([]byte, before)); err != nil {
					t.Fatal(err)
				}
				source.panic = true
				_, _ = io.Copy(io.Discard, rc)
			}()
			source.panic = false
			if !panicked {
				t.Fatal(m, "the source was not read again")
			}
			if len(r.idle) != 0 {
				t.Error(m, "the decoder was kept")
			}
			for i := 1; i < 3; i++ {
				sound(t, fmt.Sprint(m, " after ", before), r.entries[i], items[i].data)
			}
		}
	}
}

// damagedArchive changes a byte of the folder so that entry 0 still reads and
// a later entry fails to decode.
func damagedArchive(t *testing.T, items []item, m Method, password string) []byte {
	t.Helper()
	options := []WriterOption{WithMethod(m), WithoutHeaderEncoding()}
	if password != "" {
		options = append(options, WithEncryption(password), WithKeyDerivationPower(4))
	}
	b := build(t, items, options...)
	r, err := OpenBytes(b, WithPassword(password))
	if err != nil {
		t.Fatal(err)
	}
	size := int(r.main.packSizes[0])
	for at := size * 2 / 5; at < size*3/5; at++ {
		bad := bytes.Clone(b)
		bad[signatureSize+at] ^= 0xFF
		r, err := OpenBytes(bad, WithPassword(password))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.entries[0].Append(nil); err != nil {
			continue
		}
		_, err = r.entries[len(items)/2].Append(nil)
		if errors.Is(err, ErrFormat) || errors.Is(err, ErrPassword) {
			return bad
		}
	}
	t.Fatal(m, ": no suitable damage")
	return nil
}

// The sound entries of a damaged archive read right in any order, through
// readers opened before the damage was met, and at the same time.
func TestDamagedArchiveInAnyOrder(t *testing.T) {
	items := entries(6, 3000, 4)
	for _, c := range []struct {
		m        Method
		password string
	}{{LZMA2, ""}, {Deflate, ""}, {LZMA2, "secret"}} {
		b := damagedArchive(t, items, c.m, c.password)
		open := func() *Reader {
			r, err := OpenBytes(b, WithPassword(c.password))
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		// What each entry gives to a reader that has read nothing else.
		good := make([]bool, len(items))
		for i := range items {
			got, err := open().entries[i].Append(nil)
			good[i] = err == nil && bytes.Equal(got, items[i].data)
		}
		if !good[0] || good[len(items)-1] {
			t.Fatal(c.m, good)
		}
		judge := func(i int, got []byte, err error) {
			if good[i] && (err != nil || !bytes.Equal(got, items[i].data)) {
				t.Errorf("%v %q: sound entry %d: %d bytes, %v", c.m, c.password, i, len(got), err)
			} else if !good[i] && err == nil && bytes.Equal(got, items[i].data) {
				t.Errorf("%v %q: damaged entry %d reads", c.m, c.password, i)
			}
		}
		rng := rand.New(rand.NewPCG(5, 5))
		for round := range 30 {
			r := open()
			order := rng.Perm(len(items))
			readers := make([]io.ReadCloser, len(items))
			for _, i := range order {
				rc, err := r.entries[i].Open()
				if err != nil {
					judge(i, nil, err)
					continue
				}
				readers[i] = rc
			}
			var wg sync.WaitGroup
			for _, i := range rng.Perm(len(items)) {
				read := func() {
					if rc := readers[i]; rc != nil {
						got, err := io.ReadAll(rc)
						rc.Close()
						judge(i, got, err)
					}
					got, err := r.entries[i].Append(nil)
					judge(i, got, err)
				}
				if round%2 == 0 {
					read()
					continue
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					read()
				}()
			}
			wg.Wait()
			for i := range items {
				got, err := r.entries[i].Append(nil)
				judge(i, got, err)
			}
		}
	}
}
