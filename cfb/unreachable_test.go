package cfb_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"testing"

	"recursiveai.org/go/onearchive/cfb"
)

// loose has a stream and a storage below the stream "bb", which is the top of
// the tree of the root.
func loose() *node {
	return storage("",
		stream("a", pattern(5000, 1)),
		stream("bb", pattern(70, 2)),
		storage("ccc", stream("dddd", pattern(100, 3))),
	)
}

// unlinked is loose with "a" and "ccc" cut off the tree.
func unlinked(t *testing.T, major int) layout {
	t.Helper()
	l := build(major, loose())
	bb, err := open(t, l.file).Root().Lookup("bb")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []int{68, 72} {
		binary.LittleEndian.PutUint32(l.file[l.dirField(int(bb.ID), field):], noStream)
	}
	return l
}

func listed(r *cfb.Reader) map[string]*cfb.Entry {
	m := map[string]*cfb.Entry{}
	for _, e := range r.Unreachable() {
		m[e.Name] = e
	}
	return m
}

func TestUnreachable(t *testing.T) {
	if got := open(t, build(3, loose()).file).Unreachable(); len(got) != 0 {
		t.Fatal("sound file:", got)
	}
	for _, major := range []int{3, 4} {
		file := unlinked(t, major).file
		for _, opts := range [][]cfb.ReaderOption{nil, {cfb.WithRecovery()}} {
			r, err := cfb.OpenBytes(file, opts...)
			if err != nil {
				t.Fatal(err)
			}
			list := r.Unreachable()
			for i, e := range list {
				if e.Parent() != nil || i > 0 && list[i-1].ID >= e.ID {
					t.Error(e.Name, e.ID)
				}
			}
			m := listed(r)
			// The storage, and beside it what it holds.
			if len(list) != 3 || m["a"] == nil || m["ccc"] == nil || m["dddd"] == nil || r.Damage() != nil {
				t.Fatal(major, list, r.Damage())
			}
			if m["ccc"].Type != cfb.TypeStorage || m["ccc"].ChildID != m["dddd"].ID {
				t.Error("storage:", m["ccc"].Type, m["ccc"].ChildID)
			}
			for name, want := range map[string][]byte{"a": pattern(5000, 1), "dddd": pattern(100, 3)} {
				got, err := m[name].Append(nil)
				if err != nil || !bytes.Equal(got, want) || m[name].Size != int64(len(want)) {
					t.Error(name, len(got), err)
				}
			}
			if _, ok := r.Root().Child("a"); ok {
				t.Error("listed and in the tree")
			}
		}
	}
}

// An unreachable stream that is wrong does not stop the file from opening.
func TestUnreachableBroken(t *testing.T) {
	l := unlinked(t, 3)
	ids := listed(open(t, l.file))
	for name, tc := range map[string]struct {
		field int
		value uint32
		entry string
	}{
		"chain outside the file": {116, 1 << 20, "a"},
		"size past the chain":    {120, 1 << 30, "a"},
		"mini chain":             {116, 1 << 20, "dddd"},
		"a child":                {76, 1, "a"},
		"a chain of the tree":    {116, 0, "dddd"},
	} {
		b := bytes.Clone(l.file)
		if name == "a chain of the tree" {
			bb, _ := open(t, l.file).Root().Child("bb")
			tc.value = bb.StartSector
		}
		binary.LittleEndian.PutUint32(b[l.dirField(int(ids[tc.entry].ID), tc.field):], tc.value)
		r := open(t, b)
		e := listed(r)[tc.entry]
		if _, err := e.Open(); !errors.Is(err, cfb.ErrFormat) {
			t.Error(name, "Open:", err)
		}
		if got, err := e.Append([]byte("x")); !errors.Is(err, cfb.ErrFormat) || string(got) != "x" {
			t.Error(name, "Append:", err)
		}
		bb, _ := r.Root().Child("bb")
		if got, err := bb.Append(nil); err != nil || !bytes.Equal(got, pattern(70, 2)) {
			t.Error(name, "the tree:", err)
		}
	}

	// Limits are met when the stream is opened, not by refusing the file.
	r, err := cfb.OpenBytes(l.file, cfb.WithLimits(cfb.Limits{MaxTotalSize: 200, MaxEntries: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listed(r)["a"].Open(); !errors.Is(err, cfb.ErrLimit) {
		t.Error("limit:", err)
	}
	if _, err := listed(r)["dddd"].Open(); err != nil {
		t.Error("within the limit:", err)
	}
}

// A file that has to be recovered has everything in its tree.
func TestUnreachableRecovered(t *testing.T) {
	l := unlinked(t, 3)
	bb, _ := open(t, l.file).Root().Child("bb")
	binary.LittleEndian.PutUint32(l.file[l.dirField(int(bb.ID), 120):], 1<<20)
	r := recovered(t, l.file)
	if len(r.Unreachable()) != 0 {
		t.Error(r.Unreachable())
	}
	if _, err := r.Root().Lookup("ccc/dddd"); err != nil {
		t.Error(err)
	}
}

// A directory entry that no link leads to is not in the tree, and is listed
// apart.
func ExampleReader_Unreachable() {
	l := build(3, loose())
	sound, err := cfb.OpenBytes(l.file)
	if err != nil {
		log.Fatal(err)
	}
	bb, err := sound.Root().Lookup("bb")
	if err != nil {
		log.Fatal(err)
	}
	// Lose the link from "bb" to "a".
	binary.LittleEndian.PutUint32(l.file[l.dirField(int(bb.ID), 68):], noStream)
	r, err := cfb.OpenBytes(l.file)
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range r.Unreachable() {
		fmt.Println(e.SafeName(), e.Type, e.Size)
	}
	// Output: a stream 5000
}
