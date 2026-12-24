package onearchive_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive"
)

// What Entry.Open documents of a closed reader.
func TestEntryClosed(t *testing.T) {
	archives := map[string][]byte{"cabinet": storedCabinet()}
	for name, f := range map[string]onearchive.Format{"zip": onearchive.FormatZip, "7z": onearchive.FormatSevenZip} {
		var b bytes.Buffer
		w, err := onearchive.NewWriter(&b, onearchive.WithFormat(f))
		if err == nil {
			err = w.Add(&onearchive.Entry{Name: "a"}, []byte("content"))
		}
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		archives[name] = b.Bytes()
	}
	for name, data := range archives {
		a, err := onearchive.OpenBytes(data)
		if err != nil {
			t.Fatal(name, err)
		}
		opened := 0
		for e, err := range a.Entries() {
			if err != nil {
				t.Fatal(name, err)
			}
			rc, err := e.Open()
			if err != nil {
				t.Fatal(name, err)
			}
			opened++
			for range 2 {
				if err := rc.Close(); err != nil {
					t.Errorf("%s: Close: %v", name, err)
				}
				if n, err := rc.Read(make([]byte, 1)); n != 0 || !errors.Is(err, fs.ErrClosed) {
					t.Errorf("%s: Read after Close: %d, %v", name, n, err)
				}
			}
		}
		if opened == 0 {
			t.Error(name, "has no entry")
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
