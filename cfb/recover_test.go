package cfb_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/cfb"
)

// recovered opens b leniently and checks what holds for any recovered file.
func recovered(t *testing.T, b []byte, opts ...cfb.ReaderOption) *cfb.Reader {
	t.Helper()
	r, err := cfb.OpenBytes(b, append(opts, cfb.WithRecovery())...)
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, e := range r.Root().All() {
		got, err := e.Append(nil)
		if err != nil || int64(len(got)) != e.Size || e.Size > e.DeclaredSize {
			t.Fatalf("%q: %d of %d bytes: %v", e.Name, len(got), e.Size, err)
		}
		sum += e.Size
	}
	if sum > int64(len(b)) {
		t.Fatalf("%d bytes of streams from %d of file", sum, len(b))
	}
	return r
}

func kinds(r *cfb.Reader) []cfb.DamageKind {
	var k []cfb.DamageKind
	for _, d := range r.Damage() {
		k = append(k, d.Kind)
	}
	return k
}

func TestRecoverSound(t *testing.T) {
	for _, major := range []int{3, 4} {
		r := recovered(t, build(major, sample()).file)
		if d := r.Damage(); d != nil {
			t.Fatal(d)
		}
		check(t, r.Root(), sample())
	}
}

func TestRecover(t *testing.T) {
	l := build(3, sample())
	sound, err := cfb.OpenBytes(l.file)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(path string) *cfb.Entry {
		e, err := sound.Root().Lookup(path)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	damaged := func(off int, v uint32) []byte {
		b := bytes.Clone(l.file)
		binary.LittleEndian.PutUint32(b[off:], v)
		return b
	}

	// A chain that loops keeps what came before.
	larger := entry("larger")
	second := larger.StartSector + 1
	r := recovered(t, damaged(l.fat+4*int(second), larger.StartSector))
	got, _ := r.Root().Child("larger")
	if got.Size != 1024 || got.DeclaredSize != 30_000 || !got.Damaged {
		t.Error("looping chain:", got.Size, got.DeclaredSize, got.Damaged)
	}
	data, _ := got.Append(nil)
	if !bytes.Equal(data, pattern(30_000, 5)[:1024]) {
		t.Error("looping chain: content")
	}
	if d := r.Damage(); len(d) != 1 || d[0].Kind != cfb.DamagedStream || d[0].Entry != got ||
		d[0].Name != "larger" || d[0].Length != 30_000-1024 || !errors.Is(d[0].Err, cfb.ErrFormat) {
		t.Errorf("looping chain: %+v", d)
	}
	// A large stream cut below the cutoff is still read from the FAT.
	if got.InMiniStream() {
		t.Error("cut stream moved to the mini stream")
	}

	// A lost link leaves an orphan, which goes to the root.
	er := entry("deep/er")
	r = recovered(t, damaged(l.dirField(int(entry("deep").ID), 76), 1000))
	orphan, ok := r.Root().Child("er")
	if !ok || !orphan.Damaged || !slices.Equal(kinds(r), []cfb.DamageKind{cfb.BadLink, cfb.OrphanedEntry}) {
		t.Fatal("orphan:", ok, kinds(r))
	}
	if _, err := orphan.Lookup("leaf"); err != nil || orphan.ID != er.ID {
		t.Error("the orphan lost what it holds:", err)
	}

	// Names repaired in the directory.
	for name, b := range map[string][]byte{
		"unnamed-" + fmt.Sprint(entry("one").ID): damaged(l.dirField(int(entry("one").ID), 64), 0x02020000),
		"one":                                    damaged(l.dirField(int(entry("one").ID), 6), 'x'),
	} {
		r := recovered(t, b)
		e, ok := r.Root().Child(name)
		if !ok || !e.Damaged || e.Size != 1 || !slices.Contains(kinds(r), cfb.DamagedEntry) {
			t.Error(name, ok, kinds(r))
		}
	}

	// Without a FAT, or a header, nothing can be done.
	for name, b := range map[string][]byte{
		"no FAT":    damaged(76, 1<<20),
		"signature": damaged(0, 0),
		"short":     l.file[:300],
	} {
		if _, err := cfb.OpenBytes(b, cfb.WithRecovery()); !errors.Is(err, cfb.ErrFormat) {
			t.Error(name, err)
		}
	}

	// Looking for the directory is bounded.
	lost := damaged(48, 1<<20)
	r = recovered(t, lost)
	check(t, r.Root(), sample())
	if !slices.Contains(kinds(r), cfb.DamagedDirectory) {
		t.Error(kinds(r))
	}
	var le *cfb.LimitError
	_, err = cfb.OpenBytes(lost, cfb.WithRecovery(), cfb.WithMaxRecoveryBytes(100))
	if !errors.As(err, &le) || le.Limit != "MaxRecoveryBytes" {
		t.Error("recovery bytes:", err)
	}
	// Limits are not recovered from, and records are bounded by MaxEntries.
	_, err = cfb.OpenBytes(lost, cfb.WithRecovery(), cfb.WithLimits(cfb.Limits{MaxEntries: 3}))
	if !errors.Is(err, cfb.ErrLimit) {
		t.Error("entries:", err)
	}
}

// A version 3 directory chain ended too soon looks whole, but the entries that
// point beyond it show that it is not.
func TestRecoverShortDirectory(t *testing.T) {
	tree := storage("")
	for i := range 11 {
		tree.kids = append(tree.kids, stream(fmt.Sprint("stream", i), pattern(5000, byte(i))))
	}
	l := build(3, tree)
	first := l.directory/512 - 1
	b := bytes.Clone(l.file)
	binary.LittleEndian.PutUint32(b[l.fat+4*first:], endOfChain)
	r := recovered(t, b)
	check(t, r.Root(), tree)
	if !slices.Contains(kinds(r), cfb.DamagedDirectory) {
		t.Error(kinds(r))
	}
}

// Every prefix and every damaged 32-bit field gives a file or an error.
func TestRecoverAnything(t *testing.T) {
	file := build(3, message()).file
	try := func(b []byte) {
		r, err := cfb.OpenBytes(b, cfb.WithRecovery())
		if err != nil {
			if !errors.Is(err, cfb.ErrFormat) && !errors.Is(err, cfb.ErrLimit) {
				t.Fatal(err)
			}
			return
		}
		var sum int64
		for _, e := range r.Root().All() {
			got, err := e.Append(nil)
			if err != nil || int64(len(got)) != e.Size {
				t.Fatal(err)
			}
			sum += e.Size
		}
		if sum > int64(len(b)) {
			t.Fatal("more bytes than the file holds")
		}
	}
	for n := 0; n <= len(file); n += 61 {
		try(file[:n])
	}
	b := bytes.Clone(file)
	for off := 0; off+4 <= len(b); off += 4 {
		old := binary.LittleEndian.Uint32(b[off:])
		for _, v := range []uint32{0, 1, 5, 0x41414141, endOfChain, free} {
			if v != old {
				binary.LittleEndian.PutUint32(b[off:], v)
				try(b)
			}
		}
		binary.LittleEndian.PutUint32(b[off:], old)
	}
}

func ExampleWithRecovery() {
	l := build(3, message())
	sound, err := cfb.OpenBytes(l.file)
	if err != nil {
		log.Fatal(err)
	}
	body, err := sound.Root().Lookup("__attach_version1.0_#00000000/__substg1.0_3701000D/body")
	if err != nil {
		log.Fatal(err)
	}
	// Lose the FAT entry of the third sector of one stream.
	file := bytes.Clone(l.file)
	binary.LittleEndian.PutUint32(file[l.fat+4*int(body.StartSector+2):], free)
	if _, err := cfb.OpenBytes(file); err != nil {
		fmt.Println("strict: refused")
	}
	r, err := cfb.OpenBytes(file, cfb.WithRecovery())
	if err != nil {
		log.Fatal(err)
	}
	for path, e := range r.Root().All() {
		if e.Damaged {
			fmt.Println(path, e.Size, "of", e.DeclaredSize)
		}
	}
	for _, d := range r.Damage() {
		fmt.Println(d.Kind, d.Name, d.Length)
	}
	// Output:
	// strict: refused
	// __attach_version1.0_#00000000/__substg1.0_3701000D/body 1536 of 5000
	// stream body 3464
}
