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
