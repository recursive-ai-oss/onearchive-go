package ar_test

import (
	"bytes"
	"testing"

	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/internal/closetest"
)

// The long-name table is held by the Reader, not read from the archive.
func TestNameTableClosed(t *testing.T) {
	var b bytes.Buffer
	w := ar.NewWriter(&b)
	member, err := w.Create(&ar.Header{Name: "a name too long for the header"})
	if err == nil {
		err = member.Close()
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	e, err := ar.OpenBytes(b.Bytes(), ar.WithSpecialMembers()).Next()
	if err != nil || e.Name != "//" {
		t.Fatal(e, err)
	}
	rc, err := e.Open()
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	closetest.Closed(t, rc)
}
