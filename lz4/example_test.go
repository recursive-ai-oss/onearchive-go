package lz4_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"recursiveai.org/go/onearchive/lz4"
)

var message = []byte(strings.Repeat("the quick brown fox ", 50))

func ExampleCompress() {
	packed, err := lz4.Compress(nil, message, lz4.DefaultLevel)
	if err != nil {
		panic(err)
	}
	plain, err := lz4.Decompress(nil, packed)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(packed) < len(message), bytes.Equal(plain, message))
	// Output: true true
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	w, err := lz4.NewWriter(&buf, 9, lz4.WithBlockSize(64<<10), lz4.WithLinkedBlocks(), lz4.WithBlockChecksum())
	if err != nil {
		panic(err)
	}
	io.WriteString(w, "first message, ")
	w.Flush() // everything so far can now be decoded
	io.WriteString(w, "second message")
	if err := w.Close(); err != nil {
		panic(err)
	}
	io.Copy(os.Stdout, lz4.NewReader(&buf))
	// Output: first message, second message
}

func ExampleWriter_Reset() {
	var buf bytes.Buffer
	w, _ := lz4.NewWriter(&buf, lz4.DefaultLevel)
	for _, part := range []string{"one frame, ", "then another"} {
		w.Reset(&buf)
		io.WriteString(w, part)
		w.Close()
	}
	r := lz4.NewReader(&buf)
	plain, _ := io.ReadAll(r)
	fmt.Printf("%s (%d frames)\n", plain, r.Frames())
	// Output: one frame, then another (2 frames)
}

func ExampleCompressBlock() {
	block, err := lz4.CompressBlock(nil, message, 12)
	if err != nil {
		panic(err)
	}
	size, _ := lz4.DecodedBlockSize(block)
	plain, _ := lz4.DecompressBlock(nil, block)
	fmt.Println(size, len(plain))
	// Output: 1000 1000
}

func ExampleBlockEncoder() {
	e, err := lz4.NewBlockEncoder(lz4.DefaultLevel)
	if err != nil {
		panic(err)
	}
	var block []byte
	for _, m := range []string{"first", "second"} {
		block, _ = e.Append(block[:0], []byte(m))
		plain, _ := lz4.DecompressBlock(nil, block)
		fmt.Printf("%s ", plain)
	}
	// Output: first second
}

func ExampleCompressPrefixedBlock() {
	unit, _ := lz4.CompressPrefixedBlock(nil, message, lz4.DefaultLevel)
	size, _, ok := lz4.PrefixedBlockSize(unit)
	plain, err := lz4.DecompressPrefixedBlock(nil, unit)
	fmt.Println(size, ok, len(plain), err)
	// Output: 1000 true 1000 <nil>
}

func ExampleTrainDictionary() {
	var samples [][]byte
	for i := range 500 {
		samples = append(samples, fmt.Appendf(nil, `{"id":%d,"kind":"position","x":%d,"y":%d}`, i, i*7%100, i*3%100))
	}
	dict, err := lz4.TrainDictionary(samples, 4096, 7)
	if err != nil {
		panic(err)
	}
	record := []byte(`{"id":900,"kind":"position","x":12,"y":34}`)
	plain, _ := lz4.Compress(nil, record, 9)
	packed, _ := lz4.Compress(nil, record, 9, lz4.WithWriterDictionary(dict))
	back, err := lz4.Decompress(nil, packed, lz4.WithDictionaries(dict))
	fmt.Println(len(packed) < len(plain), string(back) == string(record), err)

	_, err = lz4.Decompress(nil, packed)
	fmt.Println(errors.Is(err, lz4.ErrDictionary))
	// Output:
	// true true <nil>
	// true
}

func ExampleParseHeader() {
	packed, _ := lz4.Compress(nil, message, lz4.DefaultLevel)
	h, err := lz4.ParseHeader(packed)
	size, known, _ := lz4.DecodedSize(packed)
	fmt.Println(h.BlockMaxSize, h.ContentSize, size, known, err)
	// Output: 4194304 1000 1000 true <nil>
}

func ExampleWithLimits() {
	packed, _ := lz4.Compress(nil, message, lz4.DefaultLevel)
	_, err := lz4.Decompress(nil, packed, lz4.WithLimits(lz4.Limits{MaxTotalSize: 100}))
	var limit *lz4.LimitError
	fmt.Println(errors.As(err, &limit), limit.Limit, limit.Max)
	// Output: true MaxTotalSize 100
}

func ExampleWithSkippableHandler() {
	// A skippable frame: magic number, length, content.
	stream := binary.LittleEndian.AppendUint32(nil, 0x184D2A51)
	stream = binary.LittleEndian.AppendUint32(stream, 4)
	stream = append(stream, "note"...)
	stream, _ = lz4.Compress(stream, []byte("content"), lz4.DefaultLevel)

	plain, _ := lz4.Decompress(nil, stream, lz4.WithSkippableHandler(func(variant int, data []byte) error {
		fmt.Printf("skippable %d: %s\n", variant, data)
		return nil
	}))
	fmt.Printf("%s\n", plain)
	// Output:
	// skippable 1: note
	// content
}

func ExampleWithSingleFrame() {
	first, _ := lz4.Compress(nil, []byte("first\n"), lz4.DefaultLevel)
	second, _ := lz4.Compress(nil, []byte("second\n"), lz4.DefaultLevel)

	z := lz4.NewReader(bytes.NewReader(append(first, second...)), lz4.WithSingleFrame())
	defer z.Close()
	for {
		content, err := io.ReadAll(z)
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("frame: %s", content)
		if err := z.Next(); err == io.EOF {
			break
		} else if err != nil {
			fmt.Println(err)
			return
		}
	}
	// Output:
	// frame: first
	// frame: second
}
