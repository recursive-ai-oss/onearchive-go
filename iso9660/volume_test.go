package iso9660_test

import (
	"bytes"
	"fmt"
	"log"

	"recursiveai.org/go/onearchive/iso9660"
)

func ExampleWriter_SetVolume() {
	var b bytes.Buffer
	w := iso9660.NewWriter(&b)
	fmt.Println(w.Volume().VolumeID)
	if err := w.SetVolume(iso9660.Volume{VolumeID: "BACKUP"}); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	r, err := iso9660.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.Volume().VolumeID)
	// Output:
	// CDROM
	// BACKUP
}
