package bench

import (
	"archive/tar"
	"bytes"
	"io"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
)

type file struct {
	name string
	data []byte
}

// An input is what a row works on. For a container, data is the contents of
// files one after another.
type input struct {
	data  []byte
	files []file
}

var loaded struct {
	raw, files, rawSmall, filesSmall *input
}

// smallSize is the part of the input every row is checked on before timing. It
// crosses the 32 KiB and 64 KiB windows and the 128 KiB block of zstd.
const smallSize = 256 << 10

const lzxCheckSize = 128 << 10

func isContainer(group string) bool { return group == "zip" || group == "tar" || group == "7z" }

// inputs returns the input of a group and the small part of it. The input is
// the tar file BENCH_INPUT, or a generated sample of BENCH_SAMPLE bytes.
// Containers get the tar's members, the other groups the tar itself.
func inputs(tb testing.TB, group string) (full, small *input) {
	if loaded.raw == nil {
		var data []byte
		if path := os.Getenv("BENCH_INPUT"); path != "" {
			var err error
			if data, err = os.ReadFile(path); err != nil {
				tb.Fatal(err)
			}
		} else {
			n, _ := strconv.Atoi(os.Getenv("BENCH_SAMPLE"))
			if n <= 0 {
				n = 384 << 10
			}
			data = sampleTar(n)
		}
		var in input
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				tb.Fatalf("the input must be a tar file: %v", err)
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				tb.Fatal(err)
			}
			in.files = append(in.files, file{name: h.Name, data: b})
		}
		loaded.raw = &input{data: data[:len(data):len(data)]}
		loaded.rawSmall = &input{data: data[:min(len(data), smallSize)]}
		loaded.files = join(in.files)
		var few []file
		for _, f := range in.files {
			few = append(few, file{f.name, f.data[:min(len(f.data), smallSize/len(in.files))]})
		}
		loaded.filesSmall = join(few)
	}
	if isContainer(group) {
		return loaded.files, loaded.filesSmall
	}
	if group == "lzx" {
		// The other LZX decoder fails on the sample's noise, which the tool
		// stores in an uncompressed block: the check and the sample stop short
		// of it.
		if os.Getenv("BENCH_INPUT") != "" {
			return loaded.raw, &input{data: loaded.raw.data[:min(len(loaded.raw.data), lzxCheckSize)]}
		}
		// The first half of a sample is text.
		text := &input{data: loaded.raw.data[:min(len(loaded.raw.data)/4, lzxCheckSize)]}
		return text, text
	}
	return loaded.raw, loaded.rawSmall
}

func join(files []file) *input {
	in := &input{}
	for _, f := range files {
		in.data = append(in.data, f.data...)
	}
	pos := 0
	for _, f := range files {
		in.files = append(in.files, file{f.name, in.data[pos : pos+len(f.data) : pos+len(f.data)]})
		pos += len(f.data)
	}
	return in
}

// sampleTar builds a tar of about n bytes of content: text, records and noise.
func sampleTar(n int) []byte {
	rng := rand.New(rand.NewPCG(1, 2))
	words := []string{"the", "archive", "window", "of", "a", "block", "and", "length", "distance", "symbol", "table", "stream"}
	var text, records, noise []byte
	for len(text) < n/2 {
		text = append(append(text, words[rng.IntN(len(words))]...), ' ')
	}
	for i := 0; len(records) < n/3; i++ {
		records = append(records, `{"id":`+strconv.Itoa(i)+`,"name":"item-`+strconv.Itoa(rng.IntN(500))+`","ok":true}`+"\n"...)
	}
	for len(noise) < n-n/2-n/3 {
		noise = append(noise, byte(rng.Uint32()))
	}
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range []file{{"text", text}, {"records", records}, {"noise", noise}} {
		if err := w.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.data))}); err != nil {
			panic(err)
		}
		if _, err := w.Write(f.data); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
