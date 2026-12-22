package zip_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"

	"recursiveai.org/go/onearchive/zip"
)

// readForward reads every entry from input that cannot seek and returns the
// names whose content came out whole, and those that failed.
func readForward(t *testing.T, b []byte, opts ...zip.ReaderOption) (good, bad []string, damage []zip.Damage, err error) {
	t.Helper()
	s := zip.NewStreamReader(struct{ io.Reader }{bytes.NewReader(b)}, append(opts, zip.WithRecovery())...)
	for {
		h, err := s.Next()
		if err == io.EOF {
			return good, bad, s.Damage(), nil
		}
		if err != nil {
			return good, bad, s.Damage(), err
		}
		if _, err := io.ReadAll(s); err != nil {
			bad = append(bad, h.Name)
		} else {
			good = append(good, h.Name)
		}
	}
}

func TestStreamRecovery(t *testing.T) {
	for _, descriptor := range []bool{false, true} {
		clean := build("",
			testEntry{name: "one", data: pattern(300), method: 8, descriptor: descriptor},
			testEntry{name: "two", data: pattern(400), method: 8, descriptor: descriptor},
			testEntry{name: "three", data: pattern(500), method: 8, descriptor: descriptor})
		es := entries(t, open(t, clean))
		two, three := es[1].Offset, es[2].Offset

		check := func(what string, b []byte, good, bad []string, kinds ...zip.DamageKind) []zip.Damage {
			t.Helper()
			g, f, damage, err := readForward(t, b)
			var got []zip.DamageKind
			for _, d := range damage {
				got = append(got, d.Kind)
			}
			if err != nil || !slices.Equal(g, good) || !slices.Equal(f, bad) || !slices.Equal(got, kinds) {
				t.Errorf("%s, descriptors %v: read %q, failed %q, damage %+v, %v", what, descriptor, g, f, damage, err)
			}
			return damage
		}
		check("clean", clean, []string{"one", "two", "three"}, nil)

		b := bytes.Clone(clean)
		b[two] = 'X'
		if d := check("header", b, []string{"one", "three"}, nil, zip.SkippedBytes); len(d) == 1 &&
			(d[0].Offset != two || d[0].Length != three-two) {
			t.Error("skipped", d[0].Offset, d[0].Length)
		}

		// The data starts after the header and the name; 0x07 is no block type.
		b = bytes.Clone(clean)
		b[two+30+3] = 7
		kinds := []zip.DamageKind{zip.DamagedEntry}
		if descriptor {
			// Where it ends is not known, so it is looked for.
			kinds = append(kinds, zip.SkippedBytes)
		}
		if d := check("data", b, []string{"one", "three"}, []string{"two"}, kinds...); len(d) > 0 &&
			(d[0].Offset != two || d[0].Name != "two") {
			t.Error("damaged", d[0].Offset, d[0].Name)
		}

		check("end in data", clean[:three+30+5+100], []string{"one", "two"}, []string{"three"}, zip.Truncated)
		check("end in header", clean[:three+10], []string{"one", "two"}, nil, zip.Truncated)

		// Passing over the second entry's 30 bytes and more is over a budget of 10.
		b = bytes.Clone(clean)
		b[two] = 'X'
		_, _, _, err := readForward(t, b, zip.WithMaxRecoveryBytes(10))
		var le *zip.LimitError
		if !errors.As(err, &le) || le.Limit != "MaxRecoveryBytes" {
			t.Error("budget:", err)
		}
	}

	if _, _, _, err := readForward(t, pattern(200)); !errors.Is(err, zip.ErrFormat) {
		t.Error("no entries:", err)
	}
}

// A compressed size that is too large does not hide the entry behind it.
func TestStreamRecoveryWrongSize(t *testing.T) {
	b := build("", testEntry{name: "one", data: pattern(300)}, testEntry{name: "two", data: pattern(400)})
	b[18] += 50 // the compressed size of the first local header
	good, bad, damage, err := readForward(t, b)
	if err != nil || !slices.Equal(good, []string{"two"}) || !slices.Equal(bad, []string{"one"}) || len(damage) == 0 {
		t.Error(good, bad, damage, err)
	}
}
