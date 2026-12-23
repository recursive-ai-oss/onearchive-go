package zip_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// reads opens b in recovery mode and requires the entries named by want to read
// back with the content s gave them.
func (s *swept) reads(t *testing.T, what string, b []byte, want []string, opts ...zip.ReaderOption) *zip.Reader {
	t.Helper()
	r, err := zip.OpenBytes(b, append(opts, zip.WithRecovery())...)
	if err != nil {
		t.Fatal(what, ": ", err)
	}
	var got []string
	for _, e := range entries(t, r) {
		i := slices.IndexFunc(s.spans, func(p span) bool { return p.name == e.Name })
		if c, err := e.Append(nil); err == nil && i >= 0 && bytes.Equal(c, s.spans[i].content) {
			got = append(got, e.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: read %q, want %q: %+v", what, got, want, r.Damage())
	}
	return r
}

var all = []string{"e0", "e1", "e2"}

// A signature that is not a header, with a size that runs far past the end, is
// not counted against the limits.
func TestRecoveryFalseHeaderLimits(t *testing.T) {
	s := sweepArchive(t, zip.Store, false)
	junk := []byte("PK\x03\x04junk")
	for at := 61; at <= 72; at++ {
		b := slices.Insert(slices.Clone(s.b[:s.directory]), at, junk...)
		// The entry the junk lands in may be lost. Between two it costs none.
		want := []string{"e0", "e2"}
		switch {
		case at == s.spans[1].header:
			want = all
		case at < s.spans[0].end:
			want = []string{"e1", "e2"}
		}
		s.reads(t, "insert", b, want)
	}
}

// A false header that is listed says what is wrong with it, not that it is over
// a limit, and reading it allocates nothing like what it claims.
func TestRecoveryFalseEntry(t *testing.T) {
	s := sweepArchive(t, zip.Store, false)
	fake := binary.LittleEndian.AppendUint32(nil, 0x04034b50)
	fake = append(fake, 20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	fake = binary.LittleEndian.AppendUint32(fake, 0xf0000000)
	fake = binary.LittleEndian.AppendUint32(fake, 0xf0000000)
	fake = append(fake, 4, 0, 0, 0, 'j', 'u', 'n', 'k')
	b := slices.Insert(slices.Clone(s.b[:s.directory]), s.spans[1].header, fake...)
	r := s.reads(t, "false entry", b, all)
	for _, e := range entries(t, r) {
		if e.Name != "junk" {
			continue
		}
		got, err := e.Append(nil)
		if !errors.Is(err, zip.ErrFormat) || cap(got) > 1<<20 {
			t.Error(cap(got), err)
		}
	}
}

// A name length damaged upwards does not take the entry that follows with it,
// whether or not the swallowed bytes go past the limit on names.
func TestRecoveryNameSwallows(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		method := zip.Store
		if streamed {
			method = zip.Deflate
		}
		s := sweepArchive(t, method, streamed)
		for n := 3; n < 160; n++ {
			b := bytes.Clone(s.b[:s.directory])
			b[s.spans[1].header+26] = byte(n)
			// e2 is whole even when the name takes in all of it.
			for _, limit := range []int{0, 2} {
				s.reads(t, "name", b, []string{"e0", "e2"}, zip.WithLimits(zip.Limits{MaxNameLength: limit}))
			}
		}
		// The same of the extra field length.
		for n := 1; n < 160; n++ {
			b := bytes.Clone(s.b[:s.directory])
			b[s.spans[1].header+28] = byte(n)
			// e1 itself is found again by what its data or descriptor say.
			s.reads(t, "extra", b, all)
		}
	}
}

// A streamed entry that lost a byte of its data descriptor is whole.
func TestRecoveryShortDescriptor(t *testing.T) {
	for _, method := range []zip.Method{zip.Store, zip.Deflate, zip.Zstd} {
		s := sweepArchive(t, method, true)
		for _, p := range s.spans {
			for at := p.end; at < p.next; at++ {
				b := slices.Concat(s.b[:at], s.b[at+1:s.directory])
				r := open(t, b, zip.WithRecovery())
				list := entries(t, r)
				if len(list) != 3 {
					t.Fatal(method, at, r.Damage())
				}
				for i, e := range list {
					c, err := e.Append(nil)
					// Its CRC-32 may be what lost the byte.
					if !bytes.Equal(c, s.spans[i].content) && !errors.Is(err, zip.ErrChecksum) {
						t.Error(method, at, e.Name, err)
					}
				}
			}
		}
	}
}

// A compressed stream that marks its own end says where an entry ends when the
// descriptor cannot.
func TestRecoveryOwnEndMethods(t *testing.T) {
	for _, method := range []zip.Method{zip.Deflate, zip.Deflate64, zip.BZip2, zip.LZMA, zip.Zstd, zip.XZ, zip.PPMd} {
		s := sweepArchive(t, method, true)
		zeroed := bytes.Clone(s.b[:s.directory])
		var removed []byte
		for _, p := range s.spans {
			clear(zeroed[p.end:p.next])
			removed = append(removed, s.b[p.header:p.end]...)
		}
		s.reads(t, "zeroed "+method.String(), zeroed, all)
		s.reads(t, "removed "+method.String(), removed, all)
	}
}

// What an unsure header declares does not cost the entries after it, and what
// an entry really holds is still held to the limits.
func TestRecoveryCountsWhatIsThere(t *testing.T) {
	for _, method := range []zip.Method{zip.Store, zip.Deflate} {
		s := sweepArchive(t, method, false)
		b := bytes.Clone(s.b[:s.directory])
		// e0 declares more than the archive holds, the others fit the limit.
		n := len(s.spans[0].content)
		binary.LittleEndian.PutUint32(b[18:], 5000)
		binary.LittleEndian.PutUint32(b[22:], 5000)
		limits := zip.WithLimits(zip.Limits{MaxTotalSize: int64(3 * n)})
		s.reads(t, "cut "+method.String(), b, []string{"e1", "e2"}, limits)
		// One whose size alone is damaged, with the data where it says.
		b = bytes.Clone(s.b[:s.directory])
		b[22+3] = 0x7f
		s.reads(t, "size "+method.String(), b, []string{"e1", "e2"}, limits)
		// What is really there does count.
		_, err := zip.OpenBytes(s.b[:s.directory], zip.WithRecovery(), zip.WithLimits(zip.Limits{MaxTotalSize: int64(2 * n)}))
		if !errors.Is(err, zip.ErrLimit) {
			t.Error("limit:", err)
		}
		// So does it at an end that was cut off.
		_, err = zip.OpenBytes(s.b[:s.spans[2].end-1], zip.WithRecovery(), zip.WithLimits(zip.Limits{MaxTotalSize: int64(2*n + 10)}))
		if !errors.Is(err, zip.ErrLimit) {
			t.Error("limit at a cut:", err)
		}
	}
}

// Headers that each take in the ones after them cost no more than the search
// limit.
func TestRecoveryManyFalseHeaders(t *testing.T) {
	// A header with a name of 60000 bytes, which holds other such headers.
	head := []byte("PK\x03\x04\x14\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00" +
		"\x00\x00\x00\x00\x00\x00\x00\x00\x60\xea\x00\x00\x01")
	b := bytes.Repeat(head, 1<<15)
	r, err := zip.OpenBytes(b, zip.WithRecovery(), zip.WithMaxRecoveryBytes(1<<22))
	if err == nil || r != nil && !errors.Is(err, zip.ErrLimit) {
		t.Error(r, err)
	}
}
