package onearchive_test

import (
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
)

// A refusal matches ErrHeader in every package and the Writer takes the next
// entry; a Writer that cannot be used at all does not match it.
func TestRefusedEntriesMatchErrHeader(t *testing.T) {
	tw := tar.NewWriter(io.Discard, tar.WithFormat(tar.FormatUSTAR))
	cw := cpio.NewWriter(io.Discard)
	aw := ar.NewWriter(io.Discard)
	iw := iso9660.NewWriter(io.Discard)
	sw := sevenzip.NewWriter(io.Discard)
	zw := zip.NewWriter(io.Discard)
	fw := cfb.NewWriter(io.Discard)
	rw, err := onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatTar))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		refuse func() error
		next   func() error
		also   error
	}{
		"tar": {func() error { return tw.Add(&tar.Header{Name: strings.Repeat("n", 300)}, nil) },
			func() error { return tw.Add(&tar.Header{Name: "a"}, nil) }, onearchive.ErrHeader},
		"cpio": {func() error { return cw.Add(&cpio.Header{}, nil) },
			func() error { return cw.Add(&cpio.Header{Name: "a"}, nil) }, onearchive.ErrHeader},
		"ar": {func() error { return aw.Add(&ar.Header{Name: "a", Type: fs.ModeSymlink}, nil) },
			func() error { return aw.Add(&ar.Header{Name: "a"}, nil) }, onearchive.ErrUnsupported},
		"iso9660": {func() error { return iw.Add(&iso9660.Header{Name: "a/../b"}, nil) },
			func() error { return iw.Add(&iso9660.Header{Name: "a"}, nil) }, iso9660.ErrHeader},
		"iso9660 volume": {func() error { return iw.SetVolume(iso9660.Volume{VolumeID: strings.Repeat("V", 99)}) },
			func() error { return iw.SetVolume(iso9660.Volume{VolumeID: "V"}) }, fs.ErrInvalid},
		"sevenzip": {func() error { return sw.Add(&sevenzip.Header{Name: "a", Type: sevenzip.TypeHardlink}, nil) },
			func() error { return sw.Add(&sevenzip.Header{Name: "a"}, nil) }, onearchive.ErrUnsupported},
		"zip": {func() error { return zw.Add(&zip.Header{Name: "a", Method: 1}, []byte("x")) },
			func() error { return zw.Add(&zip.Header{Name: "a"}, nil) }, onearchive.ErrUnsupported},
		"cfb": {func() error { return fw.Root().Add("a/b", nil) },
			func() error { return fw.Root().Add("a", nil) }, fs.ErrInvalid},
		"onearchive": {func() error { return rw.Add(&onearchive.Entry{Name: "s", Type: onearchive.TypeSocket}, nil) },
			func() error { return rw.Add(&onearchive.Entry{Name: "a"}, nil) }, onearchive.ErrUnsupported},
	} {
		if err := c.refuse(); !errors.Is(err, onearchive.ErrHeader) || !errors.Is(err, c.also) {
			t.Errorf("%s: refused: %v", name, err)
		}
		if err := c.next(); err != nil {
			t.Errorf("%s: after a refusal: %v", name, err)
		}
	}

	for name, err := range map[string]error{
		"cpio":     cpio.NewWriter(io.Discard, cpio.WithFormat(99)).Add(&cpio.Header{Name: "a"}, nil),
		"ar":       ar.NewWriter(io.Discard, ar.WithFormat(99)).Add(&ar.Header{Name: "a"}, nil),
		"iso9660":  iso9660.NewWriter(io.Discard, iso9660.WithLevel(99)).Add(&iso9660.Header{Name: "a"}, nil),
		"sevenzip": sevenzip.NewWriter(io.Discard, sevenzip.WithLevel(99)).Add(&sevenzip.Header{Name: "a"}, nil),
	} {
		if !errors.Is(err, fs.ErrInvalid) || errors.Is(err, onearchive.ErrHeader) {
			t.Errorf("%s: a bad option: %v", name, err)
		}
	}

	w, err := tar.NewWriter(io.Discard).Create(&tar.Header{Name: "a", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("ab")); !errors.Is(err, onearchive.ErrWriteTooLong) || errors.Is(err, onearchive.ErrHeader) {
		t.Errorf("overrun: %v", err)
	}
}
