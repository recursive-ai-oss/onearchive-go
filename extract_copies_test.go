package onearchive_test

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"recursiveai.org/go/onearchive"
)

// rarBlock frames a RAR5 header of the kind, with a data area if data is not
// nil and an extra area if extra is not nil.
func rarBlock(kind uint64, body, extra, data []byte) []byte {
	flags := uint64(0)
	if extra != nil {
		flags |= 1
	}
	if data != nil {
		flags |= 2
	}
	h := binary.AppendUvarint(binary.AppendUvarint(nil, kind), flags)
	if extra != nil {
		h = binary.AppendUvarint(h, uint64(len(extra)))
	}
	if data != nil {
		h = binary.AppendUvarint(h, uint64(len(data)))
	}
	h = append(append(h, body...), extra...)
	h = append(binary.AppendUvarint(nil, uint64(len(h))), h...)
	return append(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(h)), append(h, data...)...)
}

// rarFile is a stored file, or with target a record that stands for a copy of
// the file of that name.
func rarFile(name string, data []byte, target string) []byte {
	// File flags (a CRC follows), unpacked size, attributes.
	body := append(binary.AppendUvarint([]byte{4}, uint64(len(data))), 0)
	body = binary.LittleEndian.AppendUint32(body, crc32.ChecksumIEEE(data))
	body = append(append(body, 0, 0, byte(len(name))), name...)
	var extra []byte
	if target != "" {
		record := append([]byte{5, 5, 0, byte(len(target))}, target...) // redirection: file copy
		extra = append([]byte{byte(len(record))}, record...)
	}
	return rarBlock(2, body, extra, data)
}

func TestExtractCountsCopies(t *testing.T) {
	archive := []byte("Rar!\x1a\x07\x01\x00")
	archive = append(archive, rarBlock(1, []byte{0}, nil, nil)...)
	archive = append(archive, rarFile("a", make([]byte, 1000), "")...)
	for _, name := range []string{"b", "c", "d"} {
		archive = append(archive, rarFile(name, nil, "a")...)
	}
	archive = append(archive, rarBlock(5, []byte{0}, nil, nil)...)
	source := filepath.Join(t.TempDir(), "copies.rar")
	if err := os.WriteFile(source, archive, 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if _, err := onearchive.Extract(source, dir, onearchive.WithLimits(onearchive.Limits{MaxTotalSize: 4000})); err != nil {
		t.Fatalf("with room for every copy: %v", err)
	}
	dir = t.TempDir()
	result, err := onearchive.Extract(source, dir, onearchive.WithLimits(onearchive.Limits{MaxTotalSize: 3999}))
	var l *onearchive.LimitError
	if !errors.As(err, &l) || l.Limit != "MaxTotalSize" || l.Entry != "d" || result.Bytes != 3000 {
		t.Fatalf("%d bytes, %v", result.Bytes, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "d")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy that did not fit: %v", err)
	}
}
