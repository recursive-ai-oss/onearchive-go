package zip_test

import (
	"bytes"
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/zip"
)

// A setting that could only be ignored is refused, whatever is written.
func TestWriterSettingsRefused(t *testing.T) {
	for name, opt := range map[string]zip.WriterOption{
		"zip64 mode":           zip.WithZip64(3),
		"descriptor mode":      zip.WithDataDescriptors(3),
		"AE-3":                 zip.WithAEVersion(3),
		"AE -1":                zip.WithAEVersion(-1),
		"unused password":      zip.WithEncryption(zip.NoEncryption, "secret"),
		"level 99":             zip.WithLevel(99),
		"level far below zstd": zip.WithLevel(-1 << 30),
		"PPMd order":           zip.WithPPMd(ppmd.Params{Order: 17}),
		"PPMd memory":          zip.WithPPMd(ppmd.Params{Memory: 1<<20 + 1}),
		"PPMd unknown variant": zip.WithPPMd(ppmd.Params{Variant: 2}),
	} {
		refused(t, name, fs.ErrInvalid, opt)
	}
	refused(t, "empty password", zip.ErrPassword, zip.WithEncryption(zip.AES256, ""))
	refused(t, "ZipCrypto", zip.ErrUnsupported, zip.WithEncryption(zip.ZipCrypto, "secret"))
	refused(t, "unknown encryption", zip.ErrUnsupported, zip.WithEncryption(99, "secret"))
	for name, opt := range map[string]zip.WriterOption{
		"AE zero":        zip.WithAEVersion(0),
		"no password":    zip.WithEncryption(zip.NoEncryption, ""),
		"PPMd defaults":  zip.WithPPMd(ppmd.Params{}),
		"PPMd variant I": zip.WithPPMd(ppmd.Params{Variant: ppmd.VariantI}),
	} {
		var b bytes.Buffer
		w := zip.NewWriter(&b, opt)
		if err := w.Add(&zip.Header{Name: "a", Method: zip.PPMd}, []byte("text")); err != nil {
			t.Error(name, err)
		}
		if err := w.Close(); err != nil {
			t.Error(name, err)
		}
	}
}

// refused checks that every method that writes returns the error, whatever the
// entry, and that nothing is written.
func refused(t *testing.T, name string, want error, opt zip.WriterOption) {
	t.Helper()
	var src bytes.Buffer
	sw := zip.NewWriter(&src)
	if err := sw.Add(&zip.Header{Name: "a"}, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	e := entries(t, open(t, src.Bytes()))[0]

	var b bytes.Buffer
	w := zip.NewWriter(&b, opt)
	// Stored entries and a directory: no setting is used by them.
	for _, h := range []*zip.Header{{Name: "a"}, {Name: "d/"}} {
		_, create := w.Create(h)
		_, raw := w.CreateRaw(h)
		for method, err := range map[string]error{"Create": create, "Add": w.Add(h, nil), "CreateRaw": raw, "Copy": w.Copy(e)} {
			if !errors.Is(err, want) {
				t.Error(name, method, h.Name, err)
			}
		}
	}
	if err := w.Close(); !errors.Is(err, want) || b.Len() != 0 {
		t.Error(name, "Close:", err, b.Len())
	}
}

// Stored bytes that are not encrypted do not go into an encrypted archive.
func TestEncryptingWriterRefusesBareBytes(t *testing.T) {
	var src bytes.Buffer
	sw := zip.NewWriter(&src)
	for _, h := range []*zip.Header{{Name: "d/"}, {Name: "file", Method: zip.Deflate}, {Name: "empty"}} {
		data := []byte("the secret")
		if h.Name != "file" {
			data = nil
		}
		if err := sw.Add(h, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	from := entries(t, open(t, src.Bytes()))

	var b bytes.Buffer
	w := zip.NewWriter(&b, zip.WithEncryption(zip.AES256, "pw"))
	if err := w.Copy(from[0]); err != nil {
		t.Error("directory:", err)
	}
	for _, e := range from[1:] {
		if err := w.Copy(e); !errors.Is(err, fs.ErrInvalid) {
			t.Error("Copy", e.Name, err)
		}
	}
	// A name that is changed to a directory's does not let content through.
	renamed := *from[1]
	renamed.RawName, renamed.Name = []byte("file/"), "file/"
	if err := w.Copy(&renamed); !errors.Is(err, fs.ErrInvalid) {
		t.Error("renamed:", err)
	}
	for _, h := range []*zip.Header{
		{Name: "raw", CompressedSize: 10, Size: 10},
		{Name: "raw/", CompressedSize: 10, Size: 10},
		{Name: "d/", RawName: []byte("raw"), CompressedSize: 10, Size: 10},
	} {
		if _, err := w.CreateRaw(h); !errors.Is(err, fs.ErrInvalid) {
			t.Error("CreateRaw", h.Name, err)
		}
	}
	if _, err := w.CreateRaw(&zip.Header{Name: "raw/"}); err != nil {
		t.Error("raw directory:", err)
	}
	// Bytes the caller says are encrypted are taken, and so is such an entry.
	dst, err := w.CreateRaw(&zip.Header{Name: "sealed", Flags: zip.FlagEncrypted, CompressedSize: 3, Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b.Bytes(), []byte("the secret")) {
		t.Fatal("content in the clear")
	}
	var again bytes.Buffer
	w2 := zip.NewWriter(&again, zip.WithEncryption(zip.AES128, "other"))
	for _, e := range entries(t, open(t, b.Bytes())) {
		if err := w2.Copy(e); err != nil {
			t.Error(e.Name, err)
		}
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
}
