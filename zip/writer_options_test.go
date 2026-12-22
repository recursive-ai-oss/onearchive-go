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
		"PPMd order":           zip.WithPPMd(ppmd.Params{Order: 17}),
		"PPMd memory":          zip.WithPPMd(ppmd.Params{Memory: 1<<20 + 1}),
		"PPMd unknown variant": zip.WithPPMd(ppmd.Params{Variant: 2}),
	} {
		h := &zip.Header{Name: "a"} // stored: none of the settings is used
		var b bytes.Buffer
		w := zip.NewWriter(&b, opt)
		if _, err := w.Create(h); !errors.Is(err, fs.ErrInvalid) {
			t.Error(name, "Create:", err)
		}
		if err := w.Add(h, []byte("x")); !errors.Is(err, fs.ErrInvalid) {
			t.Error(name, "Add:", err)
		}
		if err := w.Close(); !errors.Is(err, fs.ErrInvalid) || b.Len() != 0 {
			t.Error(name, "Close:", err, b.Len())
		}
	}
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
