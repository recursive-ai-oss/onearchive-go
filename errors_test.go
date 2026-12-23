package onearchive_test

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/zip"
)

func TestErrorsMatchAcrossPackages(t *testing.T) {
	sentinels := []error{onearchive.ErrFormat, onearchive.ErrChecksum, onearchive.ErrLimit,
		onearchive.ErrPassword, onearchive.ErrUnsupported, onearchive.ErrUnsafePath}
	for i, tc := range []struct {
		err      error
		same     error // the same sentinel through another package
		sentinel int
	}{
		{&zip.FormatError{Format: "zip"}, zip.ErrFormat, 0},
		{&zip.ChecksumError{Format: "zip"}, zip.ErrChecksum, 1},
		{&zip.LimitError{Format: "zip"}, zip.ErrLimit, 2},
		{&zip.PasswordError{Format: "zip"}, zip.ErrPassword, 3},
		{&zip.UnsupportedError{Format: "zip"}, zip.ErrUnsupported, 4},
		{&onearchive.UnsafePathError{}, onearchive.ErrUnsafePath, 5},
	} {
		err := fmt.Errorf("wrapped: %w", tc.err)
		for j, s := range sentinels {
			if errors.Is(err, s) != (j == tc.sentinel) {
				t.Errorf("case %d: errors.Is(%v) = %v", i, s, errors.Is(err, s))
			}
		}
		if !errors.Is(err, tc.same) {
			t.Errorf("case %d: does not match the package's own sentinel", i)
		}
	}

	var fe *onearchive.FormatError
	err := error(&zip.FormatError{Format: "zip", Offset: 7, Err: io.ErrUnexpectedEOF})
	if !errors.As(err, &fe) || fe.Offset != 7 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncation: %v", err)
	}
	if !errors.Is(&zip.UnsupportedError{}, errors.ErrUnsupported) {
		t.Error("UnsupportedError does not match errors.ErrUnsupported")
	}
}
