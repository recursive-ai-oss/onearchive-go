package tar_test

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"testing"

	"recursiveai.org/go/onearchive/tar"
)

func ExampleWriter_WriteGlobal() {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteGlobal(map[string]string{"comment": "release 2"}); err != nil {
		log.Fatal(err)
	}
	if err := w.Add(&tar.Header{Name: "a"}, nil); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	r := tar.OpenBytes(b.Bytes())
	if _, err := r.Next(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.GlobalRecords()["comment"])
	// Output: release 2
}

func TestWriteGlobalInUSTAR(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b, tar.WithFormat(tar.FormatUSTAR))
	if err := w.WriteGlobal(map[string]string{"path": "skipped"}); err != nil || b.Len() != 0 {
		t.Error(err, b.Len())
	}
	if err := w.WriteGlobal(map[string]string{"comment": "x"}); !errors.Is(err, tar.ErrHeader) {
		t.Error(err)
	}
	if err := w.Add(&tar.Header{Name: "a"}, nil); err != nil {
		t.Error("the Writer did not stay usable:", err)
	}
}
