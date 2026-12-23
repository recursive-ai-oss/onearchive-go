package zip_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

// swept is an archive of the entries e0, e1 and e2 and where each of them is.
type swept struct {
	b         []byte
	directory int // where the central directory starts
	spans     []span
}

func sweepArchive(t testing.TB, method zip.Method, streamed bool) swept {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	var s swept
	for i := range 3 {
		name := fmt.Sprintf("e%d", i)
		content := []byte(fmt.Sprintf("content of entry %d, %d %d %d", i, i, i, i))
		h := &zip.Header{Name: name, Method: method, Modified: time.Date(2020, 1, 2, 3, 4, 6, 0, time.UTC)}
		var err error
		if streamed {
			f, cerr := w.Create(h)
			if err = cerr; err == nil {
				_, err = f.Write(content)
				err = errors.Join(err, f.Close())
			}
		} else {
			err = w.Add(h, content)
		}
		if err != nil {
			t.Fatal(err)
		}
		s.spans = append(s.spans, span{name: name, content: content})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	s.b = b.Bytes()
	s.directory = bytes.Index(s.b, []byte("PK\x01\x02"))
	r, err := zip.OpenBytes(s.b)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		p := &s.spans[i]
		p.header = int(e.Offset)
		p.data = p.header + 30 + int(s.b[p.header+26]) + int(s.b[p.header+28])
		p.end = p.data + int(e.CompressedSize)
		i++
	}
	for i := range s.spans {
		s.spans[i].next = s.directory
		if i < 2 {
			s.spans[i].next = s.spans[i+1].header
		}
	}
	return s
}

// lost returns the untouched entries that b, one byte of s.b changed, removed
// or inserted at at, does not give back.
func (s *swept) lost(t *testing.T, what string, b []byte, at int, inserted bool) (lost []string) {
	t.Helper()
	r, err := zip.OpenBytes(b, zip.WithRecovery())
	untouched := func(p span) bool {
		if inserted {
			return at <= p.header || at >= p.end
		}
		return at < p.header || at >= p.end
	}
	if err != nil {
		for _, p := range s.spans {
			if untouched(p) {
				lost = append(lost, p.name)
			}
		}
		if lost != nil {
			t.Log(what, err)
		}
		return lost
	}
	// A directory that can be used is believed, whatever is wrong with it.
	scanned := slices.ContainsFunc(r.Damage(), func(d zip.Damage) bool { return d.Kind == zip.DirectoryUnusable })
	if !scanned && at >= s.directory {
		return nil
	}
	right := map[string]bool{}
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(what, err)
		}
		i := slices.IndexFunc(s.spans, func(p span) bool { return p.name == e.Name })
		if i < 0 {
			continue
		}
		p := s.spans[i]
		c, err := e.Append(nil)
		switch {
		case bytes.Equal(c, p.content) && err == nil:
			right[e.Name] = true
		case errors.Is(err, zip.ErrChecksum) && !inserted && at >= p.end && at < p.next:
			// A damaged CRC-32 in the descriptor cannot be told from
			// damaged data.
			right[e.Name] = true
		}
	}
	for _, p := range s.spans {
		if untouched(p) && !right[p.name] {
			lost = append(lost, p.name)
		}
	}
	return lost
}

// Whatever one byte is changed, removed or inserted, every entry whose local
// header and data are untouched is read, and the archive is not refused.
//
// Two things are let pass, because nothing in the input tells them apart: a
// CRC-32 damaged in a descriptor, which reads as damaged data, and damage to a
// directory that can still be used, which is believed.
func TestRecoveryByteSweep(t *testing.T) {
	for _, kind := range []struct {
		name     string
		method   zip.Method
		streamed bool
	}{
		{"stored", zip.Store, false},
		{"deflate", zip.Deflate, true},
		{"zstd", zip.Zstd, true},
		{"stored-streamed", zip.Store, true},
	} {
		s := sweepArchive(t, kind.method, kind.streamed)
		for _, directory := range []bool{true, false} {
			whole := s.b
			if !directory {
				whole = s.b[:s.directory]
			}
			inputs, failures := 0, 0
			check := func(op string, b []byte, at int, inserted bool) {
				inputs++
				what := fmt.Sprintf("%s directory=%v: %s at %d", kind.name, directory, op, at)
				if lost := s.lost(t, what, b, at, inserted); lost != nil {
					if failures++; failures <= 12 {
						t.Errorf("%s: lost %v", what, lost)
					}
				}
			}
			for at := range whole {
				old := whole[at]
				for _, v := range []byte{old ^ 0xff, old + 1, old - 1, old + 64, 0, 0x7f} {
					if v != old {
						b := bytes.Clone(whole)
						b[at] = v
						check(fmt.Sprintf("set %#02x", v), b, at, false)
					}
				}
				check("remove", slices.Concat(whole[:at], whole[at+1:]), at, false)
				for _, v := range []byte{0, 'P', 0xff} {
					check(fmt.Sprintf("insert %#02x", v), slices.Insert(slices.Clone(whole), at, v), at, true)
				}
			}
			t.Logf("%s directory=%v: %d of %d inputs lose an untouched entry", kind.name, directory, failures, inputs)
			if failures > 0 {
				t.Errorf("%s directory=%v: %d of %d", kind.name, directory, failures, inputs)
			}
		}
	}
}
