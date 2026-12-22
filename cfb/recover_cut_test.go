package cfb_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"testing"

	"recursiveai.org/go/onearchive/cfb"
)

// shortDirectory is a file of twelve directory entries, four to a sector, whose
// directory chain ends after the first: the rest has to be searched for.
func shortDirectory() []byte {
	tree := storage("")
	for i := range 11 {
		tree.kids = append(tree.kids, stream(fmt.Sprint("stream", i), pattern(5000, byte(i))))
	}
	l := build(3, tree)
	binary.LittleEndian.PutUint32(l.file[l.fat+4*(l.directory/512-1):], endOfChain)
	return l.file
}

// A search that goes over its limit gives the Reader of what it found with the
// error.
func TestRecoverSearchCut(t *testing.T) {
	// The directory's first sector is not where the header says.
	lost := build(3, message()).file
	binary.LittleEndian.PutUint32(lost[48:], 1<<20)

	for _, tc := range []struct {
		name    string
		file    []byte
		budget  int64
		streams int // found
	}{
		{"at once, nothing found", lost, 1, 0},
		{"after one sector of the directory", shortDirectory(), 1, 3},
		{"after two sectors of the directory", shortDirectory(), 512, 7},
	} {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, tc.file, 0o600); err != nil {
			t.Fatal(err)
		}
		opts := []cfb.ReaderOption{cfb.WithRecovery(), cfb.WithMaxRecoveryBytes(tc.budget)}
		for _, open := range []func() (*cfb.Reader, error){
			func() (*cfb.Reader, error) { return cfb.OpenBytes(tc.file, opts...) },
			func() (*cfb.Reader, error) { return cfb.OpenFile(path, opts...) },
		} {
			r, err := open()
			var le *cfb.LimitError
			if r == nil || !errors.Is(err, cfb.ErrLimit) || !errors.As(err, &le) || le.Limit != "MaxRecoveryBytes" {
				t.Fatal(tc.name, r, err)
			}
			n := 0
			for _, e := range r.Root().All() {
				n++
				if b, err := e.Append(nil); err != nil || int64(len(b)) != e.Size {
					t.Error(tc.name, e.Name, err)
				}
			}
			d := r.Damage()
			last := d[len(d)-1]
			if n != tc.streams || last.Kind != cfb.SearchCut || last.Err != error(le) ||
				last.Offset <= 0 || last.Offset+last.Length != int64(len(tc.file)) {
				t.Errorf("%s: %d streams, %+v", tc.name, n, last)
			}
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}
	}

	// The record of the cut is kept when the others have reached their bound,
	// and other limits still give no Reader.
	file := shortDirectory()
	r, err := cfb.OpenBytes(file, cfb.WithRecovery(), cfb.WithMaxRecoveryBytes(1),
		cfb.WithLimits(cfb.Limits{MaxEntries: 3}))
	if r == nil || !errors.Is(err, cfb.ErrLimit) {
		t.Fatal(r, err)
	}
	if d := r.Damage(); len(d) != 4 || d[3].Kind != cfb.SearchCut {
		t.Errorf("%+v", d)
	}
	r, err = cfb.OpenBytes(file, cfb.WithRecovery(), cfb.WithMaxRecoveryBytes(1),
		cfb.WithLimits(cfb.Limits{MaxTotalSize: 1000}))
	var le *cfb.LimitError
	if r != nil || !errors.As(err, &le) || le.Limit != "MaxTotalSize" {
		t.Error(r, err)
	}
}

// A search that goes over its limit still gives what it had found. The error
// says that there may be more.
func ExampleWithMaxRecoveryBytes() {
	r, err := cfb.OpenBytes(shortDirectory(), cfb.WithRecovery(), cfb.WithMaxRecoveryBytes(512))
	if r == nil {
		log.Fatal(err)
	}
	defer r.Close()
	fmt.Println("complete:", err == nil, "- over a limit:", errors.Is(err, cfb.ErrLimit))
	found := 0
	for range r.Root().All() {
		found++
	}
	d := r.Damage()
	fmt.Println(found, "streams;", d[len(d)-1].Kind)
	// Output:
	// complete: false - over a limit: true
	// 7 streams; search cut short
}
