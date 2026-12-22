package zip_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

// span is where an entry of an archive is: its local header, its data, and what
// follows the data up to the next one.
type span struct {
	name              string
	header, data, end int // end of the data
	next              int
	content           []byte
}

// mixed is an archive of streamed and known-size entries, each with an extra
// field, and where they are.
func mixed(t *testing.T) ([]byte, []span) {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b, zip.WithDataDescriptors(zip.DescriptorAlways))
	var spans []span
	for i, name := range []string{"streamed", "known", "stored", "last"} {
		content := []byte(strings.Repeat(name+" text, ", 9+i))
		h := &zip.Header{Name: name, Method: zip.Deflate, Modified: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)}
		var err error
		switch name {
		case "streamed", "last":
			var f io.WriteCloser
			if f, err = w.Create(h); err == nil {
				_, err = f.Write(content)
				err = errors.Join(err, f.Close())
			}
		case "stored":
			h.Method = zip.Store
			err = w.Add(h, content)
		default:
			err = w.Add(h, content)
		}
		if err != nil {
			t.Fatal(err)
		}
		spans = append(spans, span{name: name, content: content})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for i, e := range entries(t, open(t, b.Bytes())) {
		s := &spans[i]
		s.header = int(e.Offset)
		s.data = s.header + 30 + int(binary.LittleEndian.Uint16(b.Bytes()[s.header+26:])+
			binary.LittleEndian.Uint16(b.Bytes()[s.header+28:]))
		s.end = s.data + int(e.CompressedSize)
		if i > 0 {
			spans[i-1].next = s.header
		}
	}
	spans[3].next = bytes.Index(b.Bytes(), []byte("PK\x01\x02"))
	return b.Bytes(), spans
}

// got opens b in recovery mode and returns the entries that read back right.
// Whatever reads without error and is not what was written must be in Damage.
func got(t *testing.T, what string, b []byte, spans []span) (map[string]bool, []zip.Damage) {
	t.Helper()
	right := map[string]bool{}
	r, err := zip.OpenBytes(b, zip.WithRecovery())
	if err != nil {
		t.Log(what, err)
		return right, nil
	}
	for _, e := range entries(t, r) {
		c, err := e.Append(nil)
		i := slices.IndexFunc(spans, func(s span) bool { return s.name == e.Name })
		switch {
		case err != nil || i < 0: // a damaged name says nothing about content
		case bytes.Equal(c, spans[i].content):
			right[e.Name] = true
		case !slices.ContainsFunc(r.Damage(), func(d zip.Damage) bool { return d.Name == e.Name }):
			t.Errorf("%s: %s has other content and no damage", what, e.Name)
		}
	}
	return right, r.Damage()
}

// Every entry whose data is whole comes back when what is damaged is its data
// descriptor, the version needed or the length of the extra field, with the
// central directory and without it.
func TestRecoveryDamagedSweep(t *testing.T) {
	clean, spans := mixed(t)
	directory := spans[3].next

	for n := range len(clean) {
		right, _ := got(t, "cut", clean[:n], spans)
		for _, s := range spans {
			if n >= s.end && !right[s.name] {
				t.Errorf("cut at %d: %s is lost", n, s.name)
			}
		}
	}
	for _, whole := range [][]byte{clean, clean[:directory]} {
		for i := range directory {
			for _, v := range []byte{clean[i] ^ 0xff, clean[i] + 1, 0, 0x7f} {
				if v == clean[i] {
					continue
				}
				b := bytes.Clone(whole)
				b[i] = v
				// Damage of other kinds, to any header, loses what it loses.
				if slices.ContainsFunc(spans, func(s span) bool {
					at := i - s.header
					return at >= 0 && i < s.data && at != 4 && at != 5 && at != 28 && at != 29
				}) {
					continue
				}
				right, damage := got(t, "corrupt", b, spans)
				for _, s := range spans {
					switch {
					case i >= s.data && i < s.end:
						continue // the data itself
					case i >= s.end && i < s.next:
						// A damaged CRC-32 cannot be told from damaged data.
						if at := i - s.end; at >= 4 && at < 8 && len(whole) == directory {
							continue
						}
					}
					if !right[s.name] {
						t.Errorf("byte %d = %#x (directory %v): %s is lost, %+v", i, v, len(whole) > directory, s.name, damage)
					}
				}
			}
		}
	}
}

// What recovery could not check, it says.
func TestRecoveryDamagedReports(t *testing.T) {
	clean, spans := mixed(t)
	directory := spans[3].next
	message := func(b []byte, name string) (string, zip.DamageKind) {
		t.Helper()
		right, damage := got(t, name, b, spans)
		for _, d := range damage {
			if d.Name == name && right[name] {
				return d.Err.Error(), d.Kind
			}
		}
		t.Fatalf("%s: no record in %+v", name, damage)
		return "", 0
	}

	// Cut inside the descriptor: with the CRC-32 and without it.
	for _, tc := range []struct {
		n         int
		unchecked bool
	}{{spans[3].end, true}, {spans[3].end + 9, false}} {
		m, k := message(clean[:tc.n], "last")
		if k != zip.Truncated || strings.Contains(m, "cannot be checked") != tc.unchecked {
			t.Error(tc.n, k, m)
		}
	}

	damaged := func(at int, v byte) []byte {
		b := bytes.Clone(clean[:directory])
		b[at] = v
		return b
	}
	for name, b := range map[string][]byte{
		"compressed size in the descriptor": damaged(spans[0].end+8, 1),
		"size in the descriptor":            damaged(spans[0].end+12, 1),
		"version needed":                    damaged(spans[0].header+5, 9),
		"extra field length":                damaged(spans[0].header+28, 1),
	} {
		if _, k := message(b, "streamed"); k != zip.DamagedEntry {
			t.Error(name, k)
		}
	}

	// A raw copy of a repaired entry reads back.
	r := open(t, damaged(spans[1].header+28, 200), zip.WithRecovery())
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, e := range entries(t, r) {
		if err := w.Copy(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for i, e := range entries(t, open(t, out.Bytes())) {
		if err := checkEntry(e, spans[i].content); err != nil {
			t.Error(e.Name, err)
		}
	}

	// Limits hold where the data itself has to say how long it is.
	_, err := zip.OpenBytes(clean[:spans[0].end], zip.WithRecovery(), zip.WithLimits(zip.Limits{MaxEntrySize: 10}))
	if !errors.Is(err, zip.ErrLimit) {
		t.Error("limit:", err)
	}
}

// Read forward, a damaged version needed where a header is expected is passed.
func TestStreamRecoveryVersion(t *testing.T) {
	clean, spans := mixed(t)
	b := bytes.Clone(clean)
	b[spans[1].header+5] = 9
	good, bad, damage, err := readForward(t, b)
	if err != nil || bad != nil || len(good) != 4 || len(damage) != 1 || damage[0].Name != "known" {
		t.Error(good, bad, damage, err)
	}
}
