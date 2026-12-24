package sevenzip

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/flate"
)

// hiding is a Deflate stream of blank empty stored blocks (RFC 1951 3.2.4) and
// then content, itself compressed: decoding it twice over produces far more in
// between than the archive holds or says it holds.
func hiding(t *testing.T, blank int, content []byte) (packed []byte, between int) {
	var inner []byte
	for len(inner) < blank {
		inner = append(inner, 0, 0, 0, 0xFF, 0xFF)
	}
	n := len(content)
	inner = append(inner, 1, byte(n), byte(n>>8), byte(^n), byte(^n>>8))
	inner = append(inner, content...)
	packed, err := flate.Compress(nil, inner, 9)
	if err != nil {
		t.Fatal(err)
	}
	return packed, len(inner)
}

// folders is an archive of n folders of the coders, each holding one file of
// content "x".
func folders(n int, packed []byte, coders []Coder, unpack []int64) []byte {
	w := &Writer{}
	var data []byte
	for i := range n {
		data = append(data, packed...)
		w.packs = append(w.packs, int64(len(packed)))
		w.files = append(w.files, wfile{name: []byte{'a' + byte(i%26), 0}})
		w.folders = append(w.folders, wfolder{coders: coders, unpack: unpack, sizes: []int64{1},
			crcs: []uint32{crc32.ChecksumIEEE([]byte("x"))}})
	}
	return wrap(data, w.header())
}

func TestOutputBetweenCodersIsCounted(t *testing.T) {
	packed, between := hiding(t, 100_000, []byte("x"))
	twice := []Coder{{Method: Deflate}, {Method: Deflate}}
	sizes := []int64{int64(between), 1}
	one := 32 * int64(between-len(packed))

	for _, n := range []int{1, 4} {
		archive := folders(n, packed, twice, sizes)
		if err := readAll(archive); err != nil {
			t.Fatalf("%d folders at the default limits: %v", n, err)
		}
		if err := readAll(archive, WithLimits(Limits{MaxTotalSize: int64(n) * one})); err != nil {
			t.Errorf("%d folders at their sum: %v", n, err)
		}
		_, err := OpenBytes(archive, WithLimits(Limits{MaxTotalSize: int64(n)*one - 1}))
		var limit *LimitError
		if !errors.As(err, &limit) || limit.Limit != "MaxTotalSize" || limit.Value != int64(n)*one {
			t.Errorf("%d folders: %v, want MaxTotalSize with %d", n, err, int64(n)*one)
		}
	}

	// A folder that cannot be decoded adds nothing.
	unknown := folders(1, packed, []Coder{{Method: Deflate}, {Method: 0x7F7F}}, sizes)
	if _, err := OpenBytes(unknown, WithLimits(Limits{MaxTotalSize: 200_000})); err != nil {
		t.Errorf("a folder of an unknown method: %v", err)
	}
}

func TestOutputBetweenCodersOfTheHeaderIsCounted(t *testing.T) {
	plain := (&Writer{}).header()
	packed, between := hiding(t, 100_000, plain)
	sum := crc32.ChecksumIEEE(plain)
	folder := wfolder{coders: []Coder{{Method: Deflate}, {Method: Deflate}}, unpack: []int64{int64(between), int64(len(plain))}}
	record := append(appendPackAndUnpack([]byte{idEncodedHeader}, 0, []int64{int64(len(packed))}, []wfolder{folder}, &sum), idEnd)
	archive := wrap(packed, record)
	if _, err := OpenBytes(archive); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBytes(archive, WithLimits(Limits{MaxTotalSize: 1 << 20})); !errors.Is(err, ErrLimit) {
		t.Errorf("got %v, want a limit error", err)
	}
}

// tally counts the bytes read from an archive.
type tally struct {
	r *bytes.Reader
	n int
}

func (c *tally) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

// Reading on after damage, or after a wrong checksum, must not decode the
// folder from its start for every entry.
func TestDamagedFolderIsDecodedOnce(t *testing.T) {
	items := make([]item, 8)
	for i := range items {
		items[i] = item{Header{Name: string(rune('a' + i))}, bytes.Repeat([]byte{byte(i)}, 100_000)}
	}
	archive := build(t, items, WithMethod(Copy), WithoutHeaderEncoding())
	for _, c := range []struct {
		name string
		do   func(b []byte, r *Reader)
		at   int // the byte changed, of the content
	}{
		{"checksums", func([]byte, *Reader) {}, 50},
		// The folder ends after three entries.
		{"data", func(_ []byte, r *Reader) { r.main.packSizes[0] = 300_000 }, -1},
	} {
		b := bytes.Clone(archive)
		if c.at >= 0 {
			for i := range items {
				b[signatureSize+i*100_000+c.at] ^= 1
			}
		}
		source := &tally{r: bytes.NewReader(b)}
		r, err := NewReader(source, int64(len(b)))
		if err != nil {
			t.Fatal(err)
		}
		c.do(b, r)
		source.n = 0
		for _, e := range r.entries {
			rc, err := e.Open()
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, rc)
			rc.Close()
			if c.at >= 0 && !errors.Is(err, ErrChecksum) || c.at < 0 && e.Index >= 3 && (n != 0 || !errors.Is(err, ErrFormat)) {
				t.Errorf("%s, entry %d: %d bytes, %v", c.name, e.Index, n, err)
			}
			var format *FormatError
			if errors.As(err, &format) && format.Entry != e.Name {
				t.Errorf("%s, entry %q: the error names %q", c.name, e.Name, format.Entry)
			}
		}
		if source.n > len(b) {
			t.Errorf("%s: %d bytes read of an archive of %d", c.name, source.n, len(b))
		}
	}
}
