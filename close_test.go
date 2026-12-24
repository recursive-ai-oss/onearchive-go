package onearchive_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/internal/closetest"
)

// closeArchives returns an archive of every format: a directory, a file and an
// empty file where the format has them.
func closeArchives(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	archives := map[string][]byte{"cabinet": storedCabinet()}
	for name, f := range map[string]onearchive.Format{
		"tar": onearchive.FormatTar, "cpio": onearchive.FormatCpio, "ar": onearchive.FormatAr,
		"iso": onearchive.FormatISO, "zip": onearchive.FormatZip, "7z": onearchive.FormatSevenZip,
		"compound file": onearchive.FormatCFB,
	} {
		var b bytes.Buffer
		w, err := onearchive.NewWriter(&b, onearchive.WithFormat(f))
		if err == nil && f != onearchive.FormatAr {
			err = w.Add(&onearchive.Entry{Name: "d", Type: onearchive.TypeDir}, nil)
		}
		if err == nil {
			err = w.Add(&onearchive.Entry{Name: "a"}, data)
		}
		if err == nil {
			err = w.Add(&onearchive.Entry{Name: "empty"}, nil)
		}
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			t.Fatal(name, err)
		}
		archives[name] = b.Bytes()
	}
	rar := append([]byte("Rar!\x1a\x07\x01\x00"), rarBlock(1, []byte{0}, nil, nil)...)
	rar = append(rar, rarFile("a", data, "")...)
	archives["rar"] = append(rar, rarBlock(5, []byte{0}, nil, nil)...)
	for name, content := range map[string][]byte{"single file": data, "compressed tar": archives["tar"]} {
		packed, err := gzip.Compress(nil, content, 6)
		if err != nil {
			t.Fatal(err)
		}
		archives[name] = packed
	}
	return archives
}

// openArchive opens archive at any offset, or forward only.
func openArchive(t *testing.T, archive []byte, forward bool) *onearchive.Archive {
	t.Helper()
	a, err := onearchive.OpenBytes(archive)
	if forward {
		a, err = onearchive.NewStreamReader(struct{ io.Reader }{bytes.NewReader(archive)})
	}
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// What Entry.Open documents of a closed reader, for every format.
func TestEntryClosed(t *testing.T) {
	for name, archive := range closeArchives(t, []byte("content")) {
		for _, forward := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/forward=%t", name, forward), func(t *testing.T) {
				opened := 0
				var entries []*onearchive.Entry
				for e, err := range openArchive(t, archive, forward).Entries() {
					if err != nil {
						t.Fatal(err)
					}
					rc, err := e.Open()
					if err != nil {
						t.Fatal(e.Name, err)
					}
					if err := rc.Close(); err != nil {
						t.Errorf("%s: Close: %v", e.Name, err)
					}
					closetest.Closed(t, rc)
					entries = append(entries, e)
					opened++
				}
				// An entry the iteration has left is opened another way.
				for _, e := range entries {
					if rc, err := e.Open(); err == nil {
						rc.Close()
						closetest.Closed(t, rc)
					}
				}
				if opened == 0 {
					t.Error("no entry")
				}
			})
		}
	}
}

// storedCabinet is a cabinet of one stored file ([MS-CAB] 2): header, folder,
// file and data block, without a checksum.
func storedCabinet() []byte {
	le := binary.LittleEndian
	b := make([]byte, 36+8+16+2+8)
	copy(b, "MSCF")
	le.PutUint32(b[16:], 44) // of the file entry
	b[24], b[25] = 3, 1
	le.PutUint16(b[26:], 1)  // folders
	le.PutUint16(b[28:], 1)  // files
	le.PutUint32(b[36:], 62) // of the data block
	le.PutUint16(b[40:], 1)  // blocks
	le.PutUint32(b[44:], 7)  // the file's size
	b[60] = 'a'
	le.PutUint16(b[66:], 7)
	le.PutUint16(b[68:], 7)
	b = append(b, "content"...)
	le.PutUint32(b[8:], uint32(len(b)))
	return b
}
