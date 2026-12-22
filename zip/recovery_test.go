package zip_test

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

var damaged = []testEntry{
	{name: "one", data: pattern(400), method: 8},
	{name: "two", data: pattern(300)},
	{name: "three", data: pattern(500), method: 8, descriptor: true},
	{name: "four", data: pattern(200)},
}

// noDirectory is build's output without its central directory.
func noDirectory(b []byte) []byte { return b[:bytes.Index(b, []byte("PK\x01\x02"))] }

// headerAt is the offset of the n-th local header.
func headerAt(b []byte, n int) int {
	at := 0
	for range n {
		at += 4 + bytes.Index(b[at+4:], []byte("PK\x03\x04"))
	}
	return at
}

type survivor struct {
	name string
	data []byte // nil if reading it fails
}

func whole(i ...int) []survivor {
	var out []survivor
	for _, i := range i {
		out = append(out, survivor{damaged[i].name, damaged[i].data})
	}
	return out
}

func recovered(t *testing.T, b []byte, want []survivor, kinds ...zip.DamageKind) []zip.Damage {
	t.Helper()
	r := open(t, b, zip.WithRecovery())
	list := entries(t, r)
	if len(list) != len(want) {
		t.Fatalf("%d entries, want %d: %+v", len(list), len(want), r.Damage())
	}
	var wg sync.WaitGroup
	for range 3 {
		for i, e := range list {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := want[i]
				if e.Name != w.name {
					t.Errorf("entry %d is %q", i, e.Name)
				} else if w.data != nil {
					if err := checkEntry(e, w.data); err != nil {
						t.Error(w.name, err)
					}
				} else {
					if _, err := e.Append(nil); !errors.Is(err, zip.ErrFormat) && !errors.Is(err, zip.ErrChecksum) {
						t.Error(w.name, "Append:", err)
					}
					if rc, err := e.Open(); err == nil {
						if _, err := io.ReadAll(rc); err == nil {
							t.Error(w.name, "read in full")
						}
					}
				}
			}()
		}
	}
	wg.Wait()
	damage := r.Damage()
	if len(damage) != len(kinds) {
		t.Fatalf("damage %+v, want kinds %v", damage, kinds)
	}
	for i, d := range damage {
		if d.Kind != kinds[i] || d.Offset < 0 || d.Length < 0 || d.Offset+d.Length > int64(len(b)) {
			t.Errorf("damage %d is %+v, want kind %v", i, d, kinds[i])
		}
	}
	return damage
}

func TestRecovery(t *testing.T) {
	clean := build("c", damaged...)
	all := whole(0, 1, 2, 3)
	recovered(t, clean, all)
	cut := noDirectory(clean)
	recovered(t, cut, all, zip.DirectoryUnusable, zip.Truncated)

	for i := 1; i < 4; i++ {
		at := headerAt(cut, i)
		// Junk in front of a header is passed over.
		junk := append(append(bytes.Clone(cut[:at]), pattern(70000)...), cut[at:]...)
		damage := recovered(t, junk, all, zip.DirectoryUnusable, zip.SkippedBytes, zip.Truncated)
		if damage[1].Offset != int64(at) || damage[1].Length != 70000 {
			t.Error("skipped", damage[1])
		}
		// A broken signature loses that entry only.
		broken := bytes.Clone(cut)
		broken[at] = 'X'
		var rest []int
		for j := range 4 {
			if j != i {
				rest = append(rest, j)
			}
		}
		recovered(t, broken, whole(rest...), zip.DirectoryUnusable, zip.SkippedBytes, zip.Truncated)
	}

	// Cut inside the last entry's data, and inside its header.
	at := headerAt(cut, 3)
	recovered(t, cut[:at+100], append(whole(0, 1, 2), survivor{name: "four"}), zip.DirectoryUnusable, zip.Truncated)
	recovered(t, cut[:at+12], whole(0, 1, 2), zip.DirectoryUnusable, zip.Truncated)
	recovered(t, cut[:at+32], whole(0, 1, 2), zip.DirectoryUnusable, zip.Truncated)

	// Damaged data is met when it is read.
	bad := bytes.Clone(clean)
	bad[headerAt(bad, 1)+localLength("two")+5] ^= 1
	recovered(t, bad, []survivor{all[0], {name: "two"}, all[2], all[3]}, zip.DamagedEntry)

	// A size too large must not hide what follows.
	wrong := bytes.Clone(cut)
	for _, field := range []int{18, 22} {
		wrong[headerAt(wrong, 1)+field+1] = 3
	}
	recovered(t, wrong, []survivor{all[0], {name: "two"}, all[2], all[3]}, zip.DirectoryUnusable, zip.DamagedEntry, zip.Truncated)
	list := entries(t, open(t, wrong, zip.WithRecovery()))
	if err := zip.NewWriter(io.Discard).Copy(list[1]); !errors.Is(err, zip.ErrFormat) {
		t.Error("copy of a cut entry:", err)
	}
}

func localLength(name string) int { return 30 + len(name) }

// An archive stored in one whose end is lost has the last end record, which
// must not be taken for the outer one's.
func TestRecoveryStoredArchiveInside(t *testing.T) {
	inner := build("", testEntry{name: "nested", data: []byte("inside")})
	outer := []testEntry{{name: "inner.zip", data: inner}, {name: "after", data: []byte("after")}}
	b := build("", outer...)
	// Cut where the outer directory starts, after the last entry's data.
	b = b[:bytes.LastIndex(b, []byte("PK\x03\x04"))+30+len("after")+len("after")]
	recovered(t, b, []survivor{{"inner.zip", inner}, {"after", []byte("after")}}, zip.DirectoryUnusable, zip.Truncated)
}

func TestRecoveryLimits(t *testing.T) {
	cut := noDirectory(build("", damaged...))
	junk := append(append(bytes.Clone(cut), make([]byte, 5000)...), cut...)
	for limit, b := range map[string][]byte{
		"MaxRecoveryBytes": junk, "MaxEntries": cut, "MaxTotalSize": cut, "MaxNameLength": cut,
	} {
		opts := []zip.ReaderOption{zip.WithRecovery(), zip.WithMaxRecoveryBytes(1000)}
		switch limit {
		case "MaxEntries":
			opts = append(opts, zip.WithLimits(zip.Limits{MaxEntries: 3}))
		case "MaxTotalSize":
			opts = append(opts, zip.WithLimits(zip.Limits{MaxTotalSize: 1000}))
		case "MaxNameLength":
			opts = append(opts, zip.WithLimits(zip.Limits{MaxNameLength: 3}))
		}
		var le *zip.LimitError
		if _, err := zip.OpenBytes(b, opts...); !errors.As(err, &le) || le.Limit != limit {
			t.Errorf("%s: %v", limit, err)
		}
	}

	for _, b := range [][]byte{nil, pattern(5000), bytes.Repeat([]byte("PK\x03\x04"), 40000)} {
		if _, err := zip.OpenBytes(b, zip.WithRecovery()); !errors.Is(err, zip.ErrFormat) {
			t.Error(len(b), err)
		}
	}
}
