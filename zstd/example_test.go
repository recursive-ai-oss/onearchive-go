package zstd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"recursiveai.org/go/onearchive/zstd"
)

// A frame of "hello, hello, hello, hello\n", and a skippable frame.
var (
	hello = []byte{
		0x28, 0xb5, 0x2f, 0xfd, 0x04, 0x58, 0x75, 0x00, 0x00, 0x40, 0x68, 0x65,
		0x6c, 0x6c, 0x6f, 0x2c, 0x20, 0x0a, 0x01, 0x00, 0x4a, 0x8a, 0x11, 0xf0,
		0x97, 0x7b, 0x2a,
	}
	note = []byte{0x50, 0x2a, 0x4d, 0x18, 4, 0, 0, 0, 'n', 'o', 't', 'e'}
)

func ExampleDecompress() {
	out, err := zstd.Decompress(nil, hello)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s", out)
	// Output: hello, hello, hello, hello
}

func ExampleNewReader() {
	z := zstd.NewReader(bytes.NewReader(hello))
	defer z.Close()
	if _, err := io.Copy(os.Stdout, z); err != nil {
		fmt.Println(err)
	}
	// Output: hello, hello, hello, hello
}

func ExampleParseHeader() {
	h, err := zstd.ParseHeader(hello)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(h.WindowSize, h.ContentSize, h.Checksum)
	// Output: 2097152 -1 true
}

func ExampleWithLimits() {
	_, err := zstd.Decompress(nil, hello, zstd.WithLimits(zstd.Limits{MaxTotalSize: 10}))
	fmt.Println(errors.Is(err, zstd.ErrLimit))
	// Output: true
}

func ExampleWithoutChecksum() {
	damaged := bytes.Clone(hello)
	damaged[len(damaged)-1] ^= 1
	_, err := zstd.Decompress(nil, damaged)
	fmt.Println(errors.Is(err, zstd.ErrChecksum))
	out, err := zstd.Decompress(nil, damaged, zstd.WithoutChecksum())
	fmt.Println(len(out), err)
	// Output:
	// true
	// 27 <nil>
}

func ExampleWithSkippableHandler() {
	handle := func(variant int, data []byte) error {
		fmt.Printf("%d: %s\n", variant, data)
		return nil
	}
	_, err := zstd.Decompress(nil, note, zstd.WithSkippableHandler(handle), zstd.WithMaxSkippableSize(64))
	if err != nil {
		fmt.Println(err)
	}
	// Output: 0: note
}

func ExampleNewDictionary() {
	d, err := zstd.NewDictionary([]byte("hello, world"), 7)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(d.ID(), d.HasEntropyTables())
	// A frame that names no dictionary decodes with or without one.
	out, _ := zstd.Decompress(nil, hello, zstd.WithDictionary(d))
	fmt.Printf("%s", out)
	// Output:
	// 7 false
	// hello, hello, hello, hello
}

func ExampleParseDictionary() {
	data, err := os.ReadFile("testdata/records.dict")
	if err != nil {
		fmt.Println(err)
		return
	}
	d, err := zstd.ParseDictionary(data)
	if err != nil {
		fmt.Println(err)
		return
	}
	frame, _ := os.ReadFile("testdata/record.zst")
	out, err := zstd.Decompress(nil, frame, zstd.WithDictionaries(d))
	fmt.Println(d.ID(), len(out), err)
	// Output: 40000 98 <nil>
}

func ExampleCompress() {
	src := bytes.Repeat([]byte("hello, "), 100)
	frame, err := zstd.Compress(nil, src, zstd.DefaultLevel)
	if err != nil {
		fmt.Println(err)
		return
	}
	out, err := zstd.Decompress(nil, frame)
	fmt.Println(len(frame) < 40, len(out), err)
	// Output: true 700 <nil>
}

func ExampleNewWriter() {
	var buf bytes.Buffer
	z, err := zstd.NewWriter(&buf, 9)
	if err != nil {
		fmt.Println(err)
		return
	}
	io.WriteString(z, "hello, ")
	if err := z.Flush(); err != nil {
		fmt.Println(err)
	}
	io.WriteString(z, "world\n")
	if err := z.Close(); err != nil {
		fmt.Println(err)
	}
	out, _ := zstd.Decompress(nil, buf.Bytes())
	fmt.Printf("%s", out)
	// Output: hello, world
}

func ExampleCompressBound() {
	fmt.Println(zstd.CompressBound(1000))
	// Output: 1025
}

func ExampleAppendSkippableFrame() {
	frames, err := zstd.AppendSkippableFrame(nil, 0, []byte("note"))
	fmt.Printf("%d %v\n", len(frames), err)
	// Output: 12 <nil>
}

// header compresses a little with the options and returns the frame's header.
func header(opts ...zstd.WriterOption) zstd.Header {
	var buf bytes.Buffer
	z, err := zstd.NewWriter(&buf, 1, opts...)
	if err != nil {
		fmt.Println(err)
		return zstd.Header{}
	}
	io.WriteString(z, "hello")
	if err := z.Close(); err != nil {
		fmt.Println(err)
	}
	h, _ := zstd.ParseHeader(buf.Bytes())
	return h
}

func ExampleWithWindowLog() {
	fmt.Println(header(zstd.WithWindowLog(20)).WindowSize)
	// Output: 1048576
}

func ExampleWithChecksum() {
	fmt.Println(header(zstd.WithChecksum()).Checksum)
	// Output: true
}

func ExampleWithContentSize() {
	fmt.Println(header().ContentSize, header(zstd.WithContentSize(5)).ContentSize)
	// Output: -1 5
}

func ExampleWithoutContentSize() {
	frame, _ := zstd.Compress(nil, []byte("hello"), 1, zstd.WithoutContentSize())
	h, _ := zstd.ParseHeader(frame)
	fmt.Println(h.ContentSize)
	// Output: -1
}

func ExampleWithSizeHint() {
	fmt.Println(header(zstd.WithSizeHint(1 << 20)).WindowSize)
	// Output: 524288
}

func ExampleWithWriterDictionary() {
	d, _ := zstd.NewDictionary([]byte(`{"user":"","action":""}`), 7)
	frame, _ := zstd.Compress(nil, []byte(`{"user":"ada","action":"open"}`), 19, zstd.WithWriterDictionary(d))
	h, _ := zstd.ParseHeader(frame)
	out, err := zstd.Decompress(nil, frame, zstd.WithDictionary(d))
	fmt.Printf("%d %s %v\n", h.DictionaryID, out, err)
	// Output: 7 {"user":"ada","action":"open"} <nil>
}

func ExampleWithoutDictionaryID() {
	d, _ := zstd.NewDictionary([]byte("hello, world"), 7)
	fmt.Println(header(zstd.WithWriterDictionary(d), zstd.WithoutDictionaryID()).DictionaryID)
	// Output: 0
}

func ExampleWithLongDistance() {
	// The default window becomes as long as the content, at most 128 MiB.
	out, err := zstd.Compress(nil, make([]byte, 100_000), 3, zstd.WithLongDistance(zstd.LongDistance{}))
	if err != nil {
		fmt.Println(err)
		return
	}
	h, err := zstd.ParseHeader(out)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(h.ContentSize, h.WindowSize <= 128<<20)
	// Output: 100000 true
}

func ExampleWithJobSize() {
	content := bytes.Repeat([]byte("onearchive "), 100_000)
	one, _ := zstd.Compress(nil, content, 3, zstd.WithJobSize(256<<10), zstd.WithWorkers(1))
	four, _ := zstd.Compress(nil, content, 3, zstd.WithJobSize(256<<10), zstd.WithWorkers(4))
	out, err := zstd.Decompress(nil, four)
	fmt.Println(bytes.Equal(one, four), bytes.Equal(out, content), err)
	// Output: true true <nil>
}

func ExampleWithWorkers() {
	var out bytes.Buffer
	z, err := zstd.NewWriter(&out, 3, zstd.WithJobSize(zstd.AutoJobSize), zstd.WithWorkers(2))
	if err != nil {
		fmt.Println(err)
		return
	}
	z.Write([]byte("short content is compressed as without jobs\n"))
	z.Close()
	plain, _ := zstd.Decompress(nil, out.Bytes())
	fmt.Printf("%s", plain)
	// Output: short content is compressed as without jobs
}

func ExampleWithOverlapSize() {
	content := bytes.Repeat([]byte("abcdefgh"), 100_000)
	out, err := zstd.Compress(nil, content, 3, zstd.WithJobSize(128<<10), zstd.WithOverlapSize(0))
	fmt.Println(len(out) < 1000, err)
	// Output: true <nil>
}

func ExampleCompressContext() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := zstd.CompressContext(ctx, nil, []byte("never compressed"), 3)
	fmt.Println(errors.Is(err, context.Canceled))
	// Output: true
}

func ExampleNewSeekableWriter() {
	var file bytes.Buffer
	z, err := zstd.NewSeekableWriter(&file, 3, zstd.WithFrameSize(100))
	if err != nil {
		fmt.Println(err)
		return
	}
	z.Write(bytes.Repeat([]byte("0123456789"), 25))
	z.Close()
	fmt.Println(z.Frames(), z.BytesIn())
	// Output: 3 250
}

func ExampleSeekableReader_ReadAt() {
	file, _ := zstd.CompressSeekable(nil, []byte("the quick brown fox"), 3, zstd.WithFrameSize(4))
	r, err := zstd.NewSeekableReader(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		fmt.Println(err)
		return
	}
	p := make([]byte, 5)
	r.ReadAt(p, 4)
	fmt.Printf("%s %d of %d\n", p, r.FramesDecoded(), r.Table().Len())
	// Output: quick 2 of 5
}

func ExampleDecompressRange() {
	file, _ := zstd.CompressSeekable(nil, []byte("the quick brown fox"), 3, zstd.WithFrameSize(4),
		zstd.WithoutSeekTableChecksums(), zstd.WithFrameOptions(zstd.WithChecksum()))
	part, err := zstd.DecompressRange(nil, file, 10, 5)
	whole, _ := zstd.DecompressSeekable(nil, file)
	fmt.Printf("%s %v\n%s\n", part, err, whole)
	// Output:
	// brown <nil>
	// the quick brown fox
}

func ExampleReadSeekTable() {
	file, _ := zstd.CompressSeekable(nil, []byte("the quick brown fox"), 3, zstd.WithFrameSize(8))
	table, err := zstd.ReadSeekTable(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		fmt.Println(err)
		return
	}
	footer, _ := zstd.ReadSeekFooter(bytes.NewReader(file), int64(len(file)))
	fmt.Println(table.Len(), table.Size(), table.Find(17), footer.Frames, footer.Checksums)
	// Output: 3 19 2 3 true
}

func ExampleSeekTableBuilder() {
	b := zstd.NewSeekTableBuilder(false)
	frame, _ := zstd.Compress(nil, []byte("one frame"), 3)
	b.Add(int64(len(frame)), 9, 0)
	file := b.Append(frame)
	out, err := zstd.DecompressSeekable(nil, file)
	table, _ := zstd.ParseSeekTable(file[len(frame):], int64(len(file)))
	fmt.Printf("%s %v %d\n", out, err, table.Len())
	// Output: one frame <nil> 1
}

// readings are many small pieces that are alike.
func readings() [][]byte {
	var samples [][]byte
	for i := range 500 {
		samples = append(samples, fmt.Appendf(nil, `{"sensor":"thermometer-%d","celsius":%d,"ok":true}`, i%9, i*7%40))
	}
	return samples
}

func ExampleTrain() {
	d, err := zstd.Train(readings(), zstd.WithDictionarySize(2048), zstd.WithTrainingID(100_000))
	if err != nil {
		fmt.Println(err)
		return
	}
	sample := []byte(`{"sensor":"thermometer-3","celsius":21,"ok":true}`)
	plain, _ := zstd.Compress(nil, sample, 3)
	small, _ := zstd.Compress(nil, sample, 3, zstd.WithWriterDictionary(d))
	out, err := zstd.Decompress(nil, small, zstd.WithDictionary(d))
	fmt.Println(d.ID(), len(d.Bytes()) <= 2048, len(small) < len(plain), bytes.Equal(out, sample), err)
	// Output: 100000 true true true <nil>
}

func ExampleSearchParameters() {
	p, err := zstd.SearchParameters(readings(), zstd.WithSegmentSizes(64), zstd.WithDmerSizes(8))
	fmt.Println(p.SegmentSize, p.DmerSize, p.Score == zstd.ScoreSquareRoot, err)
	// Output: 64 8 true <nil>
}

func ExampleSelectContent() {
	content, err := zstd.SelectContent(readings(), zstd.WithDictionarySize(1024),
		zstd.WithAlgorithm(zstd.Cover), zstd.WithParameters(zstd.CoverParameters{SegmentSize: 64}))
	fmt.Println(len(content) <= 1024, bytes.Contains(content, []byte("thermometer-")), err)
	// Output: true true <nil>
}

func ExampleBuildDictionary() {
	content := []byte(`{"sensor":"thermometer-0","celsius":0,"ok":true}`)
	d, err := zstd.BuildDictionary(content, readings(), 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(d.HasEntropyTables(), bytes.Equal(d.Content(), content))
	// Output: true true
}

func ExampleWithSingleFrame() {
	// A frame inside a larger stream.
	src := bytes.NewReader(append(bytes.Clone(hello), "and the rest\n"...))
	z := zstd.NewReader(src, zstd.WithSingleFrame())
	defer z.Close()
	if _, err := io.Copy(os.Stdout, z); err != nil {
		fmt.Println(err)
	}
	if _, err := io.Copy(os.Stdout, src); err != nil {
		fmt.Println(err)
	}
	// Output:
	// hello, hello, hello, hello
	// and the rest
}
