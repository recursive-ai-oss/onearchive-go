package zip_test

import (
	"bytes"
	"testing"
	"time"

	"recursiveai.org/go/onearchive/zip"
)

// Create and Add keep the DOS date and time of a header without Modified.
func TestDOSTimeKept(t *testing.T) {
	write := func(h *zip.Header) *zip.Entry {
		t.Helper()
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		dst, err := w.Create(h)
		if err != nil {
			t.Fatal(err)
		}
		dst.Write([]byte("x"))
		if err := w.Add(h, []byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		es := entries(t, open(t, b.Bytes()))
		if es[0].DOSDate != es[1].DOSDate || es[0].DOSTime != es[1].DOSTime {
			t.Fatal("Create and Add differ")
		}
		return es[0]
	}
	// An entry read from an archive that has the DOS fields alone, then one
	// whose date is no date, so that it reads as a zero Modified.
	for _, date := range []uint16{22629, 13<<5 | 1} {
		var raw bytes.Buffer
		w := zip.NewWriter(&raw)
		dst, err := w.CreateRaw(&zip.Header{Name: "a", DOSDate: date, DOSTime: 12516})
		if err != nil {
			t.Fatal(err)
		}
		dst.Write(nil)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		h := entries(t, open(t, raw.Bytes()))[0].Header
		if got := write(&h); got.DOSDate != date || got.DOSTime != 12516 {
			t.Error(date, "became", got.DOSDate, got.DOSTime)
		}
		h.Modified = time.Time{}
		if got := write(&h); got.DOSDate != date || got.DOSTime != 12516 {
			t.Error(date, "without Modified became", got.DOSDate, got.DOSTime)
		}
	}
	// Modified wins.
	got := write(&zip.Header{Name: "a", DOSDate: 22629, DOSTime: 12516, Modified: time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)})
	if got.DOSDate != 21<<9|2<<5|3 {
		t.Error("Modified lost:", got.DOSDate)
	}
	if got := write(&zip.Header{Name: "a"}); got.DOSDate != 1<<5|1 || got.DOSTime != 0 {
		t.Error("no time:", got.DOSDate, got.DOSTime)
	}
}
