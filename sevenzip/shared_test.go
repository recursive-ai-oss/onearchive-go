package sevenzip

import (
	"hash/crc32"
	"reflect"
	"runtime"
	"testing"
)

// A small header can declare very many folders of many coders. Folders that
// are alike share one list, which Folders does not hand out.
func TestListingSharesEqualCoderLists(t *testing.T) {
	const n = 10_000
	coders := make([]Coder, DefaultMaxCodersPerFolder)
	unpack := make([]int64, len(coders))
	for i := range coders {
		coders[i] = Coder{Method: Copy, Properties: []byte{7}}
		unpack[i] = 1
	}
	archive := folders(n, []byte("x"), coders, unpack)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r, err := OpenBytes(archive)
	if err != nil {
		t.Fatal(err)
	}
	entries := 0
	for _, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		entries++
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	// A list of its own would cost each folder more than 2 KiB.
	if held := int64(after.HeapAlloc) - int64(before.HeapAlloc); held > 1200*n {
		t.Errorf("%d folders hold %d bytes", entries, held)
	}

	got := r.Folders()
	got[0].Coders[0].Method = Deflate
	got[0].Coders[0].Properties[0] = 8
	got[0].BindPairs[0].In = 9
	got[0].PackedStreams[0] = 9
	_ = append(got[0].Coders, Coder{})
	for _, f := range []Folder{got[1], r.Folders()[0], r.Folders()[1]} {
		if f.Coders[0].Method != Copy || f.Coders[0].Properties[0] != 7 || f.BindPairs[0].In != 1 || f.PackedStreams[0] != 0 {
			t.Fatalf("a change to one folder shows in another: %+v", f.Coders[0])
		}
	}
	runtime.KeepAlive(archive)
}

// Folders are read into one scratch value, which must leave nothing of one
// folder in another.
func TestFoldersOfDifferentRecords(t *testing.T) {
	lists := [][]Coder{
		{{Method: Copy, NumIn: 1, NumOut: 1, Properties: []byte{1, 2}}, {Method: Copy, NumIn: 1, NumOut: 1}},
		{{Method: Copy, NumIn: 1, NumOut: 1, Properties: []byte{}}},
		{{Method: Copy, NumIn: 1, NumOut: 1}, {Method: Copy, NumIn: 1, NumOut: 1, Properties: []byte{3}}, {Method: Copy, NumIn: 1, NumOut: 1}},
	}
	order := []int{0, 1, 2, 1, 0, 2}
	w := &Writer{}
	for _, k := range order {
		unpack := make([]int64, len(lists[k]))
		for i := range unpack {
			unpack[i] = 1
		}
		w.packs = append(w.packs, 1)
		w.files = append(w.files, wfile{name: []byte{'a', 0}})
		w.folders = append(w.folders, wfolder{coders: lists[k], unpack: unpack, sizes: []int64{1},
			crcs: []uint32{crc32.ChecksumIEEE([]byte("x"))}})
	}
	r, err := OpenBytes(wrap([]byte("xxxxxx"), w.header()))
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range r.Folders() {
		if want := lists[order[i]]; !reflect.DeepEqual(f.Coders, want) || len(f.BindPairs) != len(want)-1 || f.BindPairs == nil {
			t.Errorf("folder %d: %#v with %d bind pairs, want %#v", i, f.Coders, len(f.BindPairs), want)
		}
	}
}
