package core

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

func wantLimit(t *testing.T, err error, name string) {
	t.Helper()
	var le *LimitError
	if name == "" {
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	} else if !errors.As(err, &le) || le.Limit != name || !errors.Is(err, ErrLimit) {
		t.Errorf("got %v, want %s", err, name)
	}
}

func TestLimitChecks(t *testing.T) {
	var def Limits
	wantLimit(t, CheckEntries(def, "zip", DefaultMaxEntries), "")
	wantLimit(t, CheckEntries(def, "zip", DefaultMaxEntries+1), "MaxEntries")
	wantLimit(t, CheckEntries(Limits{MaxEntries: 50_000_000}, "zip", 50_000_000), "")
	wantLimit(t, CheckEntries(Limits{MaxEntries: Unlimited}, "zip", math.MaxUint64), "")

	wantLimit(t, CheckName(def, "zip", strings.Repeat("a", 4096)), "")
	wantLimit(t, CheckName(def, "zip", strings.Repeat("a", 4097)), "MaxNameLength")
	wantLimit(t, CheckName(Limits{MaxNameDepth: 2}, "zip", "./a//b/"), "")
	wantLimit(t, CheckName(Limits{MaxNameDepth: 2}, "zip", `a\b/c`), "MaxNameDepth")

	var total int64
	l := Limits{MaxEntrySize: 10, MaxTotalSize: 15}
	wantLimit(t, AddSize(l, "zip", "a", 11, &total), "MaxEntrySize")
	wantLimit(t, AddSize(l, "zip", "a", 10, &total), "")
	wantLimit(t, AddSize(l, "zip", "b", 6, &total), "MaxTotalSize")
	total = 0
	wantLimit(t, AddSize(def, "zip", "a", DefaultMaxTotalSize+1, &total), "MaxTotalSize")
	big := Limits{MaxTotalSize: 1 << 40}
	wantLimit(t, AddSize(big, "zip", "a", 1<<40, &total), "")
	// A sum that overflows must not wrap round to something small.
	total = math.MaxInt64
	wantLimit(t, AddSize(big, "zip", "a", math.MaxUint64, &total), "MaxTotalSize")

	wantLimit(t, CheckWindow(def, "zstd", 8<<20, 8<<20), "")
	wantLimit(t, CheckWindow(def, "zstd", 8<<20+1, 8<<20), "MaxWindowSize")
	wantLimit(t, CheckMemory(Limits{MaxMemory: 1}, "ppmd", 2, 256<<20), "MaxMemory")
}

func TestMeter(t *testing.T) {
	m := NewMeter(Limits{MaxEntrySize: 5}, "zip", "a")
	wantLimit(t, m.Add(5, 1), "")
	wantLimit(t, m.Add(1, 1), "MaxEntrySize")

	// The ratio is judged only above the floor.
	m = NewMeter(Limits{}, "gzip", "")
	wantLimit(t, m.Add(ratioFloor, 1), "")
	wantLimit(t, m.Add(1, 1), "MaxExpansionRatio")
	m = NewMeter(Limits{}, "gzip", "")
	wantLimit(t, m.Add(ratioFloor+1000, (ratioFloor+1000)/1000+1), "")
	m = NewMeter(Limits{MaxExpansionRatio: Unlimited}, "gzip", "")
	wantLimit(t, m.Add(ratioFloor+1, 0), "")
}

func TestSource(t *testing.T) {
	s := Source{R: bytes.NewReader([]byte("abcd")), Size: 4, Format: "zip"}
	p := make([]byte, 2)
	if err := s.ReadFull(p, 2, "x"); err != nil || string(p) != "cd" {
		t.Fatal(err)
	}
	for _, off := range []int64{-1, 3, 5, math.MaxInt64} {
		if err := s.ReadFull(p, off, "x"); !errors.Is(err, ErrFormat) {
			t.Errorf("offset %d: %v", off, err)
		}
	}
	// A size that overstates the input is a truncation, not an I/O error.
	s.Size = 9
	if err := s.ReadFull(p, 3, "x"); !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
}
