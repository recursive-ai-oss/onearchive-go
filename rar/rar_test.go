package rar_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/rar"
)

// opaque hides Seek and ReadAt.
type opaque struct{ io.Reader }

func sample() []byte {
	owner := vints(nil, 6, 1|2|4|8, 4)
	owner = vints(append(owner, "root"...), 5)
	owner = vints(append(owner, "wheel"...), 0, 10)
	times := vints(nil, 3, 1|2|8|0x10)
	times = le.AppendUint32(le.AppendUint32(times, 1000000000), 1000000001)
	times = le.AppendUint32(le.AppendUint32(times, 500), 600)
	link := append(vints(nil, 5, 2, 0, 3), `a\b`...)
	return archive(
		file{name: "dir", dir: true, unix: true, mode: 0o040750},
		file{name: "dir/a.txt", data: "alpha", unix: true, mode: 0o104755, records: [][]byte{owner, times}},
		file{name: "link", mode: 0x20, size: 3, records: [][]byte{link}},
		file{name: "CMT", kind: 3, data: "skipped"},
		file{name: "packed", data: "??", size: 100, method: 3},
		file{name: "secret", data: strings.Repeat("x", 16), size: 3, records: [][]byte{vints(nil, 1, 0, 0)}},
		file{name: "b.txt", data: "bravo", mode: 1},
	)
}

func list(t *testing.T, r *rar.Reader) (entries []*rar.Entry) {
	t.Helper()
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	return entries
}

func TestRead(t *testing.T) {
	e := list(t, rar.OpenBytes(sample()))
	if len(e) != 6 {
		t.Fatalf("%d entries", len(e))
	}
	if d := e[0]; !d.IsDir() || d.Mode() != fs.ModeDir|0o750 || d.Size != 0 {
		t.Errorf("dir: %v %d", d.Mode(), d.Size)
	}
	a := e[1]
	if a.Mode() != fs.ModeSetuid|0o755 || a.UserName != "root" || a.GroupName != "wheel" || !a.HasUID || a.GID != 10 {
		t.Errorf("a: %+v", a)
	}
	if !a.Modified.Equal(time.Unix(1000000000, 500)) || !a.Accessed.Equal(time.Unix(1000000001, 600)) || !a.Created.IsZero() {
		t.Errorf("times: %v %v %v", a.Modified, a.Accessed, a.Created)
	}
	if l := e[2]; l.Redirection != rar.WindowsSymlink || l.LinkTarget != "a/b" || l.Size != 0 || l.Mode() != fs.ModeSymlink|0o644 {
		t.Errorf("link: %+v", l)
	}
	for _, c := range []struct {
		e    *rar.Entry
		want string
	}{{e[5], "bravo"}, {e[1], "alpha"}, {e[0], ""}, {e[2], ""}, {e[5], "bravo"}} {
		got, err := c.e.Append([]byte(">"))
		if err != nil || string(got) != ">"+c.want {
			t.Errorf("%s: %q, %v", c.e.Name, got, err)
		}
	}
	for i, kind := range map[int]rar.UnsupportedKind{3: rar.CompressedEntry, 4: rar.EncryptedEntry} {
		_, err := e[i].Open()
		var k *rar.KindError
		var u *rar.UnsupportedError
		if !errors.As(err, &k) || k.Kind != kind || !errors.As(err, &u) || !errors.Is(err, rar.ErrUnsupported) {
			t.Errorf("%s: %v", e[i].Name, err)
		}
	}
}

func TestSequential(t *testing.T) {
	r := rar.NewReader(opaque{bytes.NewReader(sample())})
	var previous *rar.Entry
	got := ""
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		if previous != nil && previous.Name == "dir/a.txt" {
			if _, err := previous.Append(nil); !errors.Is(err, fs.ErrClosed) {
				t.Errorf("an entry passed by: %v", err)
			}
		}
		previous = e
		if e.Method == 0 && !e.Encrypted {
			b, err := e.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			got += string(b)
		}
	}
	if got != "alphabravo" {
		t.Errorf("%q", got)
	}
}

func TestHeader(t *testing.T) {
	locator := vints(nil, 1, 3, 100, 0)
	metadata := append(vints(nil, 2, 1|2|4, 8), "a.rar\x00\x00\x00"...)
	metadata = le.AppendUint32(metadata, 1000000000)
	data := append([]byte("MZ module Rar! "+signature), header(1, 0, -1, vints(nil, 0x1c), locator, metadata)...)
	data = append(data, file{name: "CMT", kind: 3, data: "a comment\x00"}.bytes()...)
	data = append(data, endBlock(0)...)
	for _, r := range []*rar.Reader{rar.OpenBytes(data), rar.NewReader(opaque{bytes.NewReader(data)})} {
		h, err := r.Header()
		if err != nil || !h.Solid || !h.Recovery || !h.Locked || h.Volume || h.Comment != "a comment" ||
			h.SignatureOffset != 15 || h.QuickOpenOffset != 100 || h.OriginalName != "a.rar" || h.Created.Unix() != 1000000000 {
			t.Errorf("%+v %v", h, err)
		}
		if _, err := r.Next(); err != io.EOF {
			t.Errorf("Next: %v", err)
		}
	}
	for max, ok := range map[int64]bool{15: true, 14: false, -1: true, 0: true} {
		_, err := rar.OpenBytes(data, rar.WithMaxSFXSize(max)).Header()
		if (err == nil) != ok {
			t.Errorf("SFX size %d: %v", max, err)
		}
	}
	// A signature that straddles the reads of a long module.
	long := append(make([]byte, 1<<20-3), archive()...)
	if _, err := rar.OpenBytes(long).Next(); err != io.EOF {
		t.Errorf("long module: %v", err)
	}
	if !rar.Probe(bytes.NewReader(archive()), int64(len(archive()))) || rar.Probe(bytes.NewReader(data), int64(len(data))) {
		t.Error("Probe")
	}
}

func volumes(set [][]byte, seekable bool) rar.ReaderOption {
	return rar.WithVolumes(func(n int) (io.ReadCloser, error) {
		if n >= len(set) {
			return nil, fs.ErrNotExist
		}
		if seekable {
			return struct {
				*bytes.Reader
				io.Closer
			}{bytes.NewReader(set[n]), io.NopCloser(nil)}, nil
		}
		return io.NopCloser(opaque{bytes.NewReader(set[n])}), nil
	})
}

func TestEmptyCommentAndShortHeader(t *testing.T) {
	data := archive(file{name: "CMT", kind: 3})
	h, err := rar.OpenBytes(data).Header()
	if err != nil || !h.HasComment || h.Comment != "" {
		t.Errorf("%+v %v", h, err)
	}
	if h, err := rar.OpenBytes(archive()).Header(); err != nil || h.HasComment {
		t.Errorf("%+v %v", h, err)
	}
	// Cut inside the header of the first file, which starts after 16 bytes.
	_, err = rar.OpenBytes(archive(file{name: "f"})[:24]).Next()
	var short *rar.FormatError
	if !errors.As(err, &short) || short.Offset != 16 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("%v", err)
	}
}

func TestVolumes(t *testing.T) {
	content := strings.Repeat("volume after volume ", 10)
	set := split("big", content, 64, file{name: "next", data: "more"})
	if len(set) != 4 {
		t.Fatalf("%d volumes", len(set))
	}
	for _, seekable := range []bool{true, false} {
		r := rar.OpenBytes(set[0], volumes(set, seekable))
		e, err := r.Next()
		if err != nil || !e.ContinuesInNextVolume || e.Size != int64(len(content)) {
			t.Fatal(e, err)
		}
		got, err := e.Append(nil)
		if err != nil || string(got) != content {
			t.Fatalf("%q, %v", got, err)
		}
		if _, err := e.Open(); !errors.Is(err, fs.ErrClosed) {
			t.Errorf("a second read: %v", err)
		}
		next, err := r.Next()
		if err != nil || next.FirstVolume != 3 {
			t.Fatal(next, err)
		}
		if got, err := next.Append(nil); err != nil || string(got) != "more" {
			t.Errorf("%q, %v", got, err)
		}
		if _, err := r.Next(); err != io.EOF {
			t.Error(err)
		}
		r.Close()

		// Listing passes over the parts without reading them.
		if n := len(list(t, rar.OpenBytes(set[0], volumes(set, seekable)))); n != 2 {
			t.Errorf("%d entries", n)
		}
	}
	// A missing volume is met where it is needed.
	r := rar.OpenBytes(set[0], volumes(set[:2], true))
	e, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Append(nil); !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, rar.ErrFormat) {
		t.Errorf("content: %v", err)
	}
	for _, r := range []*rar.Reader{rar.OpenBytes(set[0]), rar.OpenBytes(set[0], volumes([][]byte{set[0], set[2]}, true))} {
		r.Next()
		if _, err := r.Next(); !errors.Is(err, rar.ErrFormat) {
			t.Errorf("listing: %v", err)
		}
	}
	if _, err := rar.OpenBytes(set[1]).Next(); !errors.Is(err, rar.ErrUnsupported) {
		t.Errorf("a later volume first: %v", err)
	}

	dir := t.TempDir()
	for i, v := range set {
		path := rar.VolumePath(filepath.Join(dir, "set.part1.rar"), i)
		if err := os.WriteFile(path, v, 0o666); err != nil {
			t.Fatal(err)
		}
	}
	r, err = rar.OpenFile(filepath.Join(dir, "set.part1.rar"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(list(t, r)); n != 2 {
		t.Errorf("%d entries from files", n)
	}
	if err := r.Close(); err != nil {
		t.Error(err)
	}
}

func TestVolumePath(t *testing.T) {
	for _, c := range []struct {
		first  string
		number int
		want   string
	}{
		{"a.part1.rar", 1, "a.part2.rar"}, {"d/a.PART09.RAR", 1, "d/a.PART10.RAR"}, {"a.part001.rar", 2, "a.part003.rar"},
		{"a.rar", 0, "a.rar"}, {"a.rar", 1, "a.r00"}, {"a.RAR", 101, "a.S00"}, {"a.rar", 900, "a.z99"},
		{"a.rar", 901, ""}, {"a.zip", 1, ""}, {"a.rar", -1, ""},
	} {
		if got := rar.VolumePath(c.first, c.number); got != c.want {
			t.Errorf("%s %d: %q", c.first, c.number, got)
		}
	}
}

// read lists data and reads every entry that can be read.
func read(data []byte, opts ...rar.ReaderOption) error {
	for e, err := range rar.OpenBytes(data, opts...).Entries() {
		if err != nil {
			return err
		}
		if e.Method == 0 && !e.Encrypted {
			if _, err := e.Append(nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestDamage(t *testing.T) {
	data := sample()
	for n := range len(data) {
		err := read(data[:n])
		if !errors.Is(err, rar.ErrFormat) && !errors.Is(err, rar.ErrUnsupported) {
			t.Fatalf("cut to %d: %v", n, err)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("cut to %d is not truncation: %v", n, err)
		}
		if _, err := io.ReadAll(opaque{bytes.NewReader(data[:n])}); err != nil {
			t.Fatal(err)
		}
	}
	for i := len(signature); i < len(signature)+10; i++ {
		bad := bytes.Clone(data)
		bad[i] ^= 0x40
		if err := read(bad); err == nil {
			t.Errorf("damaged header byte %d accepted", i)
		}
	}
	for name, f := range map[string]file{
		"checksum":      {name: "f", data: "abc", crc: 1},
		"BLAKE2sp":      {name: "f", data: "abc", records: [][]byte{append(vints(nil, 2, 0), make([]byte, 32)...)}},
		"stored length": {name: "f", data: "abc", size: 4},
		"long record":   {name: "f", records: [][]byte{vints(nil, 6, 1, 200)}},
	} {
		want := rar.ErrFormat
		if name == "checksum" || name == "BLAKE2sp" {
			want = rar.ErrChecksum
			if err := read(archive(f), rar.WithoutChecksum()); err != nil {
				t.Errorf("%s without checksum: %v", name, err)
			}
		}
		if err := read(archive(f)); !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, data := range map[string][]byte{
		"RAR 4":             []byte("Rar!\x1a\x07\x00rest"),
		"encrypted headers": append([]byte(signature), header(4, 0, -1, vints(nil, 0, 0))...),
	} {
		var k *rar.KindError
		if err := read(data); !errors.As(err, &k) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLimits(t *testing.T) {
	for name, limits := range map[string]rar.Limits{
		"MaxEntries":    {MaxEntries: 1},
		"MaxEntrySize":  {MaxEntrySize: 4},
		"MaxTotalSize":  {MaxTotalSize: 100},
		"MaxNameLength": {MaxNameLength: 2},
		"MaxNameDepth":  {MaxNameDepth: 1},
	} {
		err := read(sample(), rar.WithLimits(limits))
		var limit *rar.LimitError
		if !errors.As(err, &limit) || limit.Limit != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	big := archive(file{name: "CMT", kind: 3, data: strings.Repeat("c", 1<<20+1)})
	if err := read(big); !errors.Is(err, rar.ErrLimit) {
		t.Errorf("comment: %v", err)
	}
}

// The digests are Python's hashlib.blake2s in tree mode over bytes i%251.
func TestBLAKE2sp(t *testing.T) {
	for n, want := range map[int]string{
		0:     "dd0e891776933f43c7d032b08a917e25741f8aa9a12c12e1cac8801500f2ca4f",
		1:     "a6b9eecc25227ad788c99d3f236debc8da408849e9a5178978727a81457f7239",
		64:    "52603b6cbfad4966cb044cb267568385cf35f21e6c45cf30aed19832cb51e9f5",
		448:   "084f722fc814f4e5df8e34ba6945ca9489fa8e1216201a8734162c8c61306888",
		449:   "510a16c5672f80cac72b0fdc1ab07d92180060dd27fe4670738b4e5f71a34f04",
		512:   "8d9e357863298dd8364b7caf4234317f8a49f180d788b7abffb521925f1e1ff1",
		513:   "8a4bc3330497e681f15daf24fc496044a1c32bf0a837a210399e1ae4af7e92be",
		960:   "0f2a7b6918717a0d67777cca3eefaf29726ebc1ac389b08e070d63d01137f639",
		1024:  "48467549502e2d3f422870bfb1d09bce71a065735763bf654582cf46a5112793",
		1025:  "04e03e65b8f19a5f46288802b2a515bab73363262caa300ae75c0eb29c016e5a",
		4096:  "dd02c617ddc87d204cbcb5795b637368467fa516710f880e9c782b00b0dca78c",
		10000: "2c753676e60f2b13b71219e818aac97e3da391e6ac67ec258501ff540371047d",
	} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i % 251)
		}
		digest, _ := hex.DecodeString(want)
		f := file{name: "f", data: string(data), records: [][]byte{append(vints(nil, 2, 0), digest...)}}
		if err := read(archive(f)); err != nil {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

func TestContextAndClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.rar")
	data := sample()
	if err := os.WriteFile(path, data, 0o666); err != nil {
		t.Fatal(err)
	}
	r, err := rar.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	e, _ := r.Next()
	ctx, cancel := context.WithCancel(context.Background())
	rc, err := e.OpenContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := rc.Read(make([]byte, 1)); err != context.Canceled {
		t.Errorf("Read: %v", err)
	}
	if _, err := r.NextContext(ctx); err != context.Canceled {
		t.Errorf("Next: %v", err)
	}
	rc.Close()
	if _, err := rc.Read(make([]byte, 1)); err != fs.ErrClosed {
		t.Errorf("after Close: %v", err)
	}
	r.Close()
	if _, err := e.Append(nil); !errors.Is(err, os.ErrClosed) {
		t.Errorf("after the Reader is closed: %v", err)
	}

	// Close leaves a caller's source alone.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r = rar.NewReader(f)
	r.Next()
	r.Close()
	if _, err := r.Next(); err != nil {
		t.Errorf("caller's source: %v", err)
	}
}

func FuzzReader(f *testing.F) {
	f.Add(sample())
	set := split("big", strings.Repeat("v", 100), 40)
	f.Add(set[0])
	f.Add(append([]byte("junk"), archive(file{name: "CMT", kind: 3, data: "c"}, file{name: "a", data: "b"})...))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, in := range []io.Reader{bytes.NewReader(data), opaque{bytes.NewReader(data)}} {
			// The input stands in for the later volumes too.
			r := rar.NewReader(in, rar.WithLimits(rar.Limits{MaxTotalSize: 1 << 20, MaxEntries: 100}),
				rar.WithVolumes(func(n int) (io.ReadCloser, error) {
					if n > 3 {
						return nil, fs.ErrNotExist
					}
					return io.NopCloser(bytes.NewReader(data)), nil
				}))
			for e, err := range r.Entries() {
				if err != nil {
					break
				}
				got, err := e.Append(nil)
				if err == nil && !e.SizeUnknown && int64(len(got)) != e.Size {
					t.Fatalf("%d bytes of %d", len(got), e.Size)
				}
			}
			r.Close()
		}
	})
}

// Data without a signature is not data that was cut short.
func TestNoSignature(t *testing.T) {
	for in, truncated := range map[string]bool{"": true, "Rar!": true, "xar!\x1a\x07\x01\x00 and more": false} {
		_, err := rar.OpenBytes([]byte(in)).Next()
		if !errors.Is(err, rar.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) != truncated {
			t.Errorf("%q: %v", in, err)
		}
	}
}
