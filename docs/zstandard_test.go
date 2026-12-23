package docs_test

import (
	"bytes"
	"fmt"
	"log"

	"recursiveai.org/go/onearchive/zstd"
)

func Example_dictionary() {
	var samples [][]byte
	for i := range 1000 {
		samples = append(samples, fmt.Appendf(nil,
			`{"id":%d,"sensor":"thermometer-%d","celsius":%d,"ok":true}`, i, i%7, 15+i%11))
	}
	dict, err := zstd.Train(samples, zstd.WithDictionarySize(4096))
	if err != nil {
		log.Fatal(err)
	}
	saved := dict.Bytes() // keep this; both sides need it

	loaded, err := zstd.ParseDictionary(saved)
	if err != nil {
		log.Fatal(err)
	}
	message := []byte(`{"id":4711,"sensor":"thermometer-3","celsius":21,"ok":true}`)
	alone, err := zstd.Compress(nil, message, 3)
	if err != nil {
		log.Fatal(err)
	}
	small, err := zstd.Compress(nil, message, 3, zstd.WithWriterDictionary(loaded))
	if err != nil {
		log.Fatal(err)
	}
	back, err := zstd.Decompress(nil, small, zstd.WithDictionary(loaded))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(small) < len(alone), bytes.Equal(back, message))
	// Output: true true
}

func Example_seekable() {
	var out bytes.Buffer
	w, err := zstd.NewSeekableWriter(&out, 3, zstd.WithFrameSize(64<<10))
	if err != nil {
		log.Fatal(err)
	}
	for i := range 100_000 {
		if _, err := fmt.Fprintf(w, "line %06d\n", i); err != nil {
			log.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	file := bytes.NewReader(out.Bytes())
	r, err := zstd.NewSeekableReader(file, file.Size())
	if err != nil {
		log.Fatal(err)
	}
	line := make([]byte, 12)
	if _, err := r.ReadAt(line, 12*50_000); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", line)
	// Output: line 050000
}
