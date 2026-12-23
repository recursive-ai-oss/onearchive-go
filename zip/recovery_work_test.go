package zip_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// falseHeader is a local header and nothing that bears it out.
type falseHeader struct {
	flags, method uint16
	csize, size   uint32
	name          string
	extraLen      uint16
	data          []byte
}

func (h falseHeader) append(b []byte) []byte {
	le := binary.LittleEndian
	b = le.AppendUint32(b, 0x04034b50)
	b = le.AppendUint16(b, 20)
	b = le.AppendUint16(b, h.flags)
	b = le.AppendUint16(b, h.method)
	b = le.AppendUint32(b, 0)
	b = le.AppendUint32(b, 0x12345678)
	b = le.AppendUint32(b, h.csize)
	b = le.AppendUint32(b, h.size)
	b = le.AppendUint16(b, uint16(len(h.name)))
	b = le.AppendUint16(b, h.extraLen)
	b = append(b, h.name...)
	return append(b, h.data...)
}

// falseShapes make the i-th header of a file of n bytes.
var falseShapes = map[string]func(i, n int) falseHeader{
	"streamed stored": func(int, int) falseHeader { return falseHeader{flags: 8, name: "a", data: []byte{0, 0, 0}} },
	"stored to the end": func(i, n int) falseHeader {
		left := uint32(max(n-i*34-31, 0))
		return falseHeader{csize: left, size: left, name: "a", data: []byte{0, 0, 0}}
	},
	"two sizes":  func(int, int) falseHeader { return falseHeader{csize: 100, size: 7, name: "a", data: []byte{0, 0, 0}} },
	"huge sizes": func(int, int) falseHeader { return falseHeader{csize: 1 << 31, size: 1 << 31, name: "a"} },
	"deflate":    func(int, int) falseHeader { return falseHeader{flags: 8, method: 8, name: "a", data: []byte{0, 0, 0}} },
	"zstd": func(int, int) falseHeader {
		return falseHeader{flags: 8, method: 93, name: "a", data: []byte{0x28, 0xb5, 0x2f, 0xfd}}
	},
	"lzma": func(int, int) falseHeader {
		return falseHeader{flags: 10, method: 14, name: "a", data: []byte{9, 20, 5, 0, 0x5d, 0, 0, 1, 0, 0}}
	},
	"long name":  func(int, int) falseHeader { return falseHeader{flags: 8, name: "\x01", data: make([]byte, 8)} },
	"long extra": func(int, int) falseHeader { return falseHeader{flags: 8, name: "a", extraLen: 0xffff} },
	"descriptors": func(int, int) falseHeader {
		return falseHeader{flags: 8, name: "a", data: []byte("PK\x07\x08\x00\x00\x00\x00\x10\x00\x00\x00\x10\x00\x00\x00")}
	},
}

// falseHeaders is about n bytes of the headers that shape makes, each asked for
// by its place.
func falseHeaders(n int, shape func(i int) func(i, n int) falseHeader) []byte {
	var b []byte
	for i := 0; len(b) < n; i++ {
		b = shape(i)(i, n).append(b)
	}
	return b
}

// countingAt counts the bytes read.
type countingAt struct {
	r io.ReaderAt
	n int64
}

func (c *countingAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// recoveryWork is the bytes read and looked at to recover b.
func recoveryWork(t *testing.T, b []byte, opts ...zip.ReaderOption) (int64, *zip.Reader, error) {
	t.Helper()
	in := &countingAt{r: bytes.NewReader(b)}
	r, err := zip.NewReader(in, int64(len(b)), append(opts, zip.WithRecovery())...)
	work := in.n
	if r != nil {
		work += r.RecoverySteps()
	}
	return work, r, err
}

// The work recovery does grows with the input, not with its square, however
// many headers lead nowhere. The entry at the end makes the Reader open, so
// that what it did can be seen.
func TestRecoveryManyFalseHeaders(t *testing.T) {
	var good bytes.Buffer
	w := zip.NewWriter(&good)
	if err := w.Add(&zip.Header{Name: "good", Method: zip.Store}, []byte("kept")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	entry := good.Bytes()[:bytes.Index(good.Bytes(), []byte("PK\x01\x02"))]

	shapes := map[string]func(i int) func(i, n int) falseHeader{}
	var names []string
	for name, s := range falseShapes {
		shapes[name] = func(int) func(int, int) falseHeader { return s }
		names = append(names, name)
	}
	slices.Sort(names)
	rng := rand.New(rand.NewPCG(1, 2))
	var mix []string
	for range 1000 {
		mix = append(mix, names[rng.IntN(len(names))])
	}
	shapes["mix"] = func(i int) func(int, int) falseHeader { return falseShapes[mix[i%len(mix)]] }

	for name, shape := range shapes {
		var work [2]int64
		for i, n := range []int{1 << 17, 1 << 18} {
			b := append(falseHeaders(n, shape), entry...)
			var r *zip.Reader
			var err error
			work[i], r, err = recoveryWork(t, b)
			if r == nil || err != nil && !errors.Is(err, zip.ErrLimit) {
				t.Fatal(name, r, err)
			}
			t.Logf("%s: %d bytes, work %d a byte, %v", name, len(b), work[i]/int64(len(b)), err)
		}
		if work[1] > 3*work[0] || work[1] > 2000<<18 {
			t.Errorf("%s: work %d, then %d for twice the input", name, work[0], work[1])
		}
	}

	// A search stopped at its limit keeps what it had found and says so.
	b := append(bytes.Clone(entry), falseHeaders(1<<17, shapes["streamed stored"])...)
	_, r, err := recoveryWork(t, b, zip.WithMaxRecoveryBytes(1<<12))
	if r == nil || !errors.Is(err, zip.ErrLimit) {
		t.Fatal(r, err)
	}
	found, d := entries(t, r), r.Damage()
	if len(found) == 0 || found[0].Name != "good" || d[len(d)-1].Kind != zip.SearchCut {
		t.Error(len(found), d[len(d)-1])
	} else if got, err := found[0].Append(nil); err != nil || string(got) != "kept" {
		t.Error(string(got), err)
	}
}

// Once searches for the end of stored data have found nothing too often, the
// next such entry is not looked for, and Damage says that the search stopped.
func TestRecoveryStoredSearchGivenUp(t *testing.T) {
	s := sweepArchive(t, zip.Store, true)
	// e0 without the first byte of its descriptor's CRC-32.
	at := s.spans[0].end + 4
	entry := slices.Concat(s.b[:at], s.b[at+1:s.spans[0].next])

	// An entry in front, so that there is always something to open.
	first := sweepArchive(t, zip.Store, false)
	front := first.b[first.spans[2].header:first.spans[2].next]

	cuts := func(falseBytes int) (found bool, n int) {
		shape := falseShapes["streamed stored"]
		b := falseHeaders(falseBytes, func(int) func(int, int) falseHeader { return shape })
		r, err := zip.OpenBytes(slices.Concat(front, b, entry), zip.WithRecovery())
		if err != nil {
			t.Fatal(falseBytes, err)
		}
		for _, e := range entries(t, r) {
			found = found || e.Name == "e0"
		}
		for _, d := range r.Damage() {
			if d.Kind == zip.SearchCut {
				if !errors.Is(d.Err, zip.ErrLimit) {
					t.Error(d.Err)
				}
				n++
			}
		}
		return found, n
	}
	if found, n := cuts(100); !found || n != 0 {
		t.Error("a few false headers:", found, n)
	}
	if found, n := cuts(1 << 16); found || n != 1 {
		t.Error("many false headers:", found, n)
	}
	// With nothing found, the error says it.
	shape := falseShapes["streamed stored"]
	b := falseHeaders(1<<16, func(int) func(int, int) falseHeader { return shape })
	if _, err := zip.OpenBytes(b, zip.WithRecovery()); !errors.Is(err, zip.ErrLimit) || !errors.Is(err, zip.ErrFormat) {
		t.Error(err)
	}
}
