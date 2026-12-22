package sevenzip_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/sevenzip"
)

func TestWriterSettingsRanges(t *testing.T) {
	type opts = []sevenzip.WriterOption
	for _, c := range []struct {
		name string
		opts opts
		ok   bool
	}{
		{"delta 0", opts{sevenzip.WithDeltaDistance(0)}, false},
		{"delta 1", opts{sevenzip.WithDeltaDistance(1)}, true},
		{"delta 256", opts{sevenzip.WithDeltaDistance(256)}, true},
		{"delta 257", opts{sevenzip.WithDeltaDistance(257)}, false},
		{"solid block -1", opts{sevenzip.WithSolidBlockSize(-1)}, false},
		{"solid block 0", opts{sevenzip.WithSolidBlockSize(0)}, true},
		{"solid block 1", opts{sevenzip.WithSolidBlockSize(1)}, true},
		{"dictionary 4095", opts{sevenzip.WithDictionarySize(4095)}, false},
		{"dictionary 4096", opts{sevenzip.WithDictionarySize(4096)}, true},
		{"dictionary over, unused", opts{sevenzip.WithMethod(sevenzip.Copy), sevenzip.WithDictionarySize(768<<20 + 1)}, false},
		{"dictionary and WithLZMA", opts{sevenzip.WithDictionarySize(4096), sevenzip.WithLZMA(5)}, false},
		{"bad preset, unused", opts{sevenzip.WithMethod(sevenzip.Copy), sevenzip.WithLZMA(10, lzma.WithExtreme())}, false},
		{"PPMd order 1", opts{sevenzip.WithPPMd(1, 0)}, false},
		{"PPMd order 2", opts{sevenzip.WithPPMd(2, 0)}, true},
		{"PPMd order 64", opts{sevenzip.WithPPMd(64, 0)}, true},
		{"PPMd order 65", opts{sevenzip.WithPPMd(65, 0)}, false},
		{"PPMd memory 1", opts{sevenzip.WithPPMd(0, 1)}, false},
		{"PPMd memory 2048", opts{sevenzip.WithPPMd(0, 2048)}, true},
		{"power -1", opts{sevenzip.WithKeyDerivationPower(-1)}, false},
		{"power 0", opts{sevenzip.WithKeyDerivationPower(0)}, true},
		{"power 24", opts{sevenzip.WithKeyDerivationPower(24)}, true},
		{"power 25", opts{sevenzip.WithKeyDerivationPower(25)}, false},
		{"empty password", opts{sevenzip.WithEncryption("")}, false},
		{"empty password after one", opts{sevenzip.WithEncryption("pw"), sevenzip.WithEncryption("")}, false},
	} {
		err := sevenzip.NewWriter(io.Discard, c.opts...).Close()
		if c.ok && err != nil || !c.ok && !errors.Is(err, sevenzip.ErrHeader) {
			t.Errorf("%s: accepted should be %v, got %v", c.name, c.ok, err)
		}
	}
}

// Every method that writes returns a wrong setting, and nothing is written.
func TestWriterSettingsRefusedEverywhere(t *testing.T) {
	var b bytes.Buffer
	w := sevenzip.NewWriter(&b, sevenzip.WithEncryption(""))
	h := &sevenzip.Header{Name: "a"}
	_, create := w.Create(h)
	link := &sevenzip.Header{Name: "l", Type: sevenzip.TypeSymlink, Linkname: "a"}
	for method, err := range map[string]error{
		"Create": create, "Add": w.Add(h, []byte("secret")), "AddFrom": w.AddFrom(link, nil), "Close": w.Close(),
	} {
		if !errors.Is(err, fs.ErrInvalid) || !errors.Is(err, sevenzip.ErrHeader) {
			t.Error(method, err)
		}
	}
	if b.Len() != 0 {
		t.Error(b.Len(), "bytes written")
	}
}
