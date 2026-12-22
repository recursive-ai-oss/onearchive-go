package zip_test

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// holed is an archive without a directory, with 5000 bytes to be passed over
// after its first two entries.
func holed() (b []byte, hole int64) {
	first := noDirectory(build("", testEntry{name: "one", data: pattern(30)}, testEntry{name: "two", data: pattern(40)}))
	rest := noDirectory(build("", testEntry{name: "three", data: pattern(50)}))
	return slices.Concat(first, make([]byte, 5000), rest), int64(len(first))
}

// A scan that goes over its limit gives the Reader of what it found with the
// error.
func TestRecoverySearchCut(t *testing.T) {
	half, hole := holed()
	front := append(make([]byte, 100), half...)

	for _, tc := range []struct {
		name   string
		input  []byte
		want   []string
		budget int64
		offset int64
	}{
		{"at once, nothing found", front, nil, 10, 0},
		{"halfway", half, []string{"one", "two"}, 1000, hole},
	} {
		path := filepath.Join(t.TempDir(), "f.zip")
		if err := os.WriteFile(path, tc.input, 0o600); err != nil {
			t.Fatal(err)
		}
		opts := []zip.ReaderOption{zip.WithRecovery(), zip.WithMaxRecoveryBytes(tc.budget), zip.WithLazyDirectory()}
		for _, open := range []func() (*zip.Reader, error){
			func() (*zip.Reader, error) { return zip.OpenBytes(tc.input, opts...) },
			func() (*zip.Reader, error) { return zip.OpenFile(path, opts...) },
		} {
			r, err := open()
			var le *zip.LimitError
			if r == nil || !errors.Is(err, zip.ErrLimit) || !errors.As(err, &le) || le.Limit != "MaxRecoveryBytes" {
				t.Fatal(tc.name, r, err)
			}
			var names []string
			for e, err := range r.Entries() {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := e.Append(nil); err != nil {
					t.Error(tc.name, err)
				}
				names = append(names, e.Name)
			}
			d := r.Damage()
			last := d[len(d)-1]
			if !slices.Equal(names, tc.want) || d[0].Kind != zip.DirectoryUnusable || last.Kind != zip.SearchCut ||
				last.Err != error(le) || last.Offset != tc.offset || last.Offset+last.Length != int64(len(tc.input)) {
				t.Errorf("%s: %q, %+v", tc.name, names, d)
			}
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}

		// Read forward, the same entries come before the same error.
		good, bad, d, err := readForward(t, tc.input, zip.WithMaxRecoveryBytes(tc.budget))
		if !errors.Is(err, zip.ErrLimit) || !slices.Equal(good, tc.want) || bad != nil ||
			len(d) == 0 || d[len(d)-1].Kind != zip.SearchCut || d[len(d)-1].Err != err {
			t.Errorf("%s, forward: %q %q %+v %v", tc.name, good, bad, d, err)
		}
	}
}

// A scan that goes over its limit still gives what it had found. The error says
// that there may be more.
func ExampleWithMaxRecoveryBytes() {
	input, _ := holed()
	r, err := zip.OpenBytes(input, zip.WithRecovery(), zip.WithMaxRecoveryBytes(1000))
	if r == nil {
		log.Fatal(err)
	}
	defer r.Close()
	fmt.Println("complete:", err == nil, "- over a limit:", errors.Is(err, zip.ErrLimit))
	for e := range r.Entries() {
		fmt.Println("found", e.Name)
	}
	d := r.Damage()
	fmt.Println("cut short:", d[len(d)-1].Kind == zip.SearchCut)
	// Output:
	// complete: false - over a limit: true
	// found one
	// found two
	// cut short: true
}
