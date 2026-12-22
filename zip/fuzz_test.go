package zip_test

import (
	"bytes"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

var fuzzLimits = zip.WithLimits(zip.Limits{MaxEntries: 1000, MaxTotalSize: 1 << 20})

func seeds(f *testing.F) {
	small := []testEntry{
		{name: "d/"}, {name: "d/s", data: pattern(30)},
		{name: "d/f", data: pattern(90), method: 8},
		{name: "g", data: pattern(40), method: 8, descriptor: true},
		{name: "h", data: pattern(10), descriptor: true},
		{name: "l", data: []byte("d/s"), attrs: 0o120777 << 16},
		{name: "t", extra: []byte{0x55, 0x54, 5, 0, 1, 1, 0, 0, 0, 1, 0, 8, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	}
	f.Add(build("comment", small...))
	f.Add(append([]byte("stub"), build("", small...)...))
	f.Add(reorder(build("", small...)))
	f.Add(build(""))
}

func FuzzReader(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		zip.Probe(bytes.NewReader(b), int64(len(b)))
		var names [2][]string
		var errs [2]error
		for i, opts := range [][]zip.ReaderOption{{fuzzLimits}, {fuzzLimits, zip.WithLazyDirectory()}} {
			r, err := zip.OpenBytes(b, opts...)
			if errs[i] = err; err != nil {
				continue
			}
			r.Comment()
			for e, err := range r.Entries() {
				if err != nil {
					t.Fatal("a checked directory failed:", err)
				}
				names[i] = append(names[i], e.Name)
				e.Mode()
				e.Encryption()
				if rc, err := e.Open(); err == nil {
					n, err := io.Copy(io.Discard, rc)
					if err == nil && n != e.Size {
						t.Fatal("wrong size accepted")
					}
					rc.Close()
				}
				e.Append(nil)
				e.OpenRaw()
			}
		}
		if (errs[0] == nil) != (errs[1] == nil) || len(names[0]) != len(names[1]) {
			t.Fatal("lazy reading differs:", errs[0], errs[1])
		}
	})
}

func FuzzStreamReader(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, read := range []bool{true, false} {
			s := zip.NewStreamReader(bytes.NewReader(b), fuzzLimits)
			for {
				if _, err := s.Next(); err != nil {
					break
				}
				if read {
					io.Copy(io.Discard, s)
				}
			}
		}
	})
}

// Whatever can be read can be copied, and reads the same from the copy.
func FuzzCopy(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := zip.OpenBytes(b, fuzzLimits)
		if err != nil {
			return
		}
		var out bytes.Buffer
		w := zip.NewWriter(&out)
		var copied []*zip.Entry
		for e := range r.Entries() {
			if err := w.Copy(e); err != nil {
				return // a local header that does not agree, or names too long to store
			}
			copied = append(copied, e)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		again, err := zip.OpenBytes(out.Bytes(), zip.WithLimits(zip.Limits{MaxNameLength: zip.Unlimited, MaxNameDepth: zip.Unlimited}))
		if err != nil {
			t.Fatal("the copy does not open:", err)
		}
		i := 0
		for e := range again.Entries() {
			a, aerr := copied[i].Append(nil)
			b, berr := e.Append(nil)
			if aerr == nil && (berr != nil || !bytes.Equal(a, b)) {
				t.Fatal("the copy reads differently:", e.Name, berr)
			}
			i++
		}
		if i != len(copied) {
			t.Fatal("entries lost")
		}
	})
}

func FuzzRecovery(f *testing.F) {
	seeds(f)
	b := build("", damaged...)
	f.Add(noDirectory(b))
	f.Add(b[:len(b)/2])
	f.Add(append(pattern(100), noDirectory(b)...))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := zip.OpenBytes(b, fuzzLimits, zip.WithRecovery(), zip.WithMaxRecoveryBytes(1<<20))
		if err != nil {
			return
		}
		for e, err := range r.Entries() {
			if err != nil {
				t.Fatal(err)
			}
			e.Append(nil)
			if rc, err := e.Open(); err == nil {
				io.Copy(io.Discard, rc)
			}
			if raw, err := e.OpenRaw(); err == nil {
				io.Copy(io.Discard, raw)
			}
		}
		for _, d := range r.Damage() {
			if d.Offset < 0 || d.Length < 0 || d.Offset+d.Length > int64(len(b)) {
				t.Fatalf("damage outside the input: %+v", d)
			}
		}
	})
}

// Encrypted entries, and damaged archives read forward.
func FuzzEncrypted(f *testing.F) {
	const password = "p"
	for _, m := range []zip.Method{zip.Store, zip.Deflate, zip.LZMA, zip.PPMd} {
		for _, descriptors := range []zip.DescriptorMode{zip.DescriptorAlways, zip.DescriptorAuto} {
			b := &memFile{}
			w := zip.NewWriter(b, zip.WithEncryption(zip.AES128, password), zip.WithDataDescriptors(descriptors),
				zip.WithRandom(bytes.NewReader(pattern(64))))
			if err := w.Add(&zip.Header{Name: "a", Method: m}, pattern(100)); err != nil {
				f.Fatal(err)
			}
			dst, err := w.Create(&zip.Header{Name: "b", Method: m})
			if err != nil {
				f.Fatal(err)
			}
			dst.Write(pattern(50))
			if err := w.Close(); err != nil {
				f.Fatal(err)
			}
			f.Add(b.b)
			f.Add(b.b[:len(b.b)*2/3])
		}
	}
	// Traditional encryption: the headers of an entry, its data being noise.
	f.Add(build("", testEntry{name: "z", data: pattern(40), flags: 1}, testEntry{name: "y", data: pattern(40), flags: 9}))
	f.Fuzz(func(t *testing.T, b []byte) {
		opts := []zip.ReaderOption{fuzzLimits, zip.WithPassword(password), zip.WithMaxRecoveryBytes(1 << 20),
			zip.WithLimits(zip.Limits{MaxEntries: 100, MaxTotalSize: 1 << 20, MaxMemory: 1 << 20, MaxWindowSize: 1 << 20})}
		if r, err := zip.OpenBytes(b, opts...); err == nil {
			for e, err := range r.Entries() {
				if err != nil {
					t.Fatal(err)
				}
				e.Append(nil)
			}
		}
		for _, read := range []bool{true, false} {
			s := zip.NewStreamReader(bytes.NewReader(b), append(opts, zip.WithRecovery())...)
			for {
				if _, err := s.Next(); err != nil {
					break
				}
				if read {
					io.Copy(io.Discard, s)
				}
			}
			for _, d := range s.Damage() {
				if d.Offset < 0 || d.Length < 0 || d.Offset+d.Length > int64(len(b)) {
					t.Fatalf("damage outside the input: %+v", d)
				}
			}
		}
	})
}
