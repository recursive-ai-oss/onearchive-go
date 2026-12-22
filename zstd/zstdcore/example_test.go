package zstdcore_test

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"recursiveai.org/go/onearchive/checksum"
	"recursiveai.org/go/onearchive/zstd"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// A compressor of its own: blocks of 16 KiB, so that a reader gets its first
// bytes early, matched and written with the parts of the format.
func Example() {
	src := bytes.Repeat([]byte("a line of a log file that says much the same every time\n"), 1000)

	params, err := zstdcore.LevelParameters(5, int64(len(src)), 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	var finder zstdcore.MatchFinder
	if err := finder.Reset(params); err != nil {
		fmt.Println(err)
		return
	}
	var block zstdcore.Block
	var writer zstdcore.BlockWriter
	out, err := zstdcore.AppendFrameHeader(nil, zstdcore.FrameHeader{
		WindowLog: params.WindowLog, HasContentSize: true, ContentSize: int64(len(src)), Checksum: true,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	for start := 0; start < len(src); start += 16 << 10 {
		end := min(start+16<<10, len(src))
		// The finder sees the history in front of the block.
		if err := finder.Find(&block, src[:end], start, writer.Repeats(), nil); err != nil {
			fmt.Println(err)
			return
		}
		if out, err = writer.AppendBlock(out, &block, src[start:end], end == len(src)); err != nil {
			fmt.Println(err)
			return
		}
	}
	out = binary.LittleEndian.AppendUint32(out, uint32(checksum.XXH64(src, 0)))

	back, err := zstd.Decompress(nil, out)
	fmt.Println(len(src), len(out) < 200, bytes.Equal(back, src), err)
	// Output: 56000 true true <nil>
}

// Looking inside a frame: each block, and what decodes from it.
func ExampleBlockDecoder() {
	src := bytes.Repeat([]byte("zstd "), 100)
	frame, err := zstd.Compress(nil, src, 3)
	if err != nil {
		fmt.Println(err)
		return
	}
	h, err := zstd.ParseHeader(frame)
	if err != nil {
		fmt.Println(err)
		return
	}
	var d zstdcore.BlockDecoder
	d.Reset(h.WindowSize, nil, nil)
	out := make([]byte, len(src)+zstdcore.Slack)
	op := 0
	for at, last := h.Length, false; !last && len(frame)-at >= 3; {
		v := int(frame[at]) | int(frame[at+1])<<8 | int(frame[at+2])<<16
		kind, size := zstdcore.BlockKind(v>>1&3), v>>3
		last = v&1 != 0
		at += 3
		if kind != zstdcore.CompressedBlock || size > len(frame)-at {
			fmt.Println("not what this frame holds")
			return
		}
		n, err := d.Decode(frame[at:at+size], out, 0, op, min(op+d.BlockSize(), len(src)))
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("compressed block: %d bytes of content\n", n-op)
		op, at = n, at+size
	}
	fmt.Println(bytes.Equal(out[:op], src))
	// Output:
	// compressed block: 500 bytes of content
	// true
}

// The literals of a block, coded with a tree of their own.
func ExampleHuffmanEncodingTable() {
	data := []byte("abracadabra, abracadabra")
	var histogram [256]uint32
	for _, c := range data {
		histogram[c]++
	}
	var enc zstdcore.HuffmanEncodingTable
	if err := enc.Build(histogram[:], 0); err != nil {
		fmt.Println(err)
		return
	}
	tree, err := enc.AppendDescription(nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	stream, err := enc.AppendStream(nil, data)
	if err != nil {
		fmt.Println(err)
		return
	}
	var dec zstdcore.HuffmanTable
	if _, err := dec.ReadDescription(tree); err != nil {
		fmt.Println(err)
		return
	}
	back := make([]byte, len(data))
	err = dec.Decode(back, stream)
	fmt.Printf("%s %v\n", back, err)
	// Output: abracadabra, abracadabra <nil>
}

// A seek table for frames written some other way makes them a seekable file.
func ExampleSeekTableBuilder() {
	b := zstdcore.NewSeekTableBuilder(false)
	frame, _ := zstd.Compress(nil, []byte("one frame"), 3)
	b.Add(int64(len(frame)), 9, 0)
	file := b.Append(frame)
	out, err := zstd.DecompressSeekable(nil, file)
	table, _ := zstdcore.ParseSeekTable(file[len(frame):], int64(len(file)), zstdcore.Limits{})
	fmt.Printf("%s %v %d\n", out, err, table.Len())
	// Output: one frame <nil> 1
}

func ExampleReadSeekFooter() {
	file, _ := zstd.CompressSeekable(nil, []byte("the quick brown fox"), 3, zstd.WithFrameSize(8))
	footer, err := zstdcore.ReadSeekFooter(bytes.NewReader(file), int64(len(file)), zstdcore.Limits{})
	fmt.Println(footer.Frames, footer.Checksums, err)
	// Output: 3 true <nil>
}
