package iso9660_test

import (
	"bytes"
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive/iso9660"
)

func TestTreeRange(t *testing.T) {
	var image bytes.Buffer
	if err := iso9660.NewWriter(&image).Close(); err != nil {
		t.Fatal(err)
	}
	for tree, ok := range map[iso9660.Tree]bool{
		iso9660.TreeAuto: true, iso9660.TreeJoliet: true, iso9660.TreeJoliet + 1: false,
	} {
		_, err := iso9660.OpenBytes(image.Bytes(), iso9660.WithTree(tree))
		if ok && err != nil || !ok && !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("tree %d: %v", uint8(tree), err)
		}
	}
}
