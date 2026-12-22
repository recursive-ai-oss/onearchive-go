package cab_test

import (
	"encoding/binary"

	"recursiveai.org/go/onearchive/flate"
)

var le = binary.LittleEndian

type folder struct {
	method uint16
	blocks []block
}

type block struct {
	data []byte
	size int // of its content
}

type file struct {
	name         string
	folder       uint16
	offset, size int
	attributes   uint16
}

func checksum(sum uint32, p []byte) uint32 {
	for ; len(p) >= 4; p = p[4:] {
		sum ^= le.Uint32(p)
	}
	var tail uint32
	for _, c := range p {
		tail = tail<<8 | uint32(c)
	}
	return sum ^ tail
}

// build lays out a cabinet: header, folders, files, then the data blocks.
func build(folders []folder, files []file) []byte {
	table := 36 + 8*len(folders)
	data := table
	for _, f := range files {
		data += 16 + len(f.name) + 1
	}
	b := make([]byte, 36)
	copy(b, "MSCF")
	le.PutUint32(b[16:], uint32(table))
	b[24], b[25] = 3, 1
	le.PutUint16(b[26:], uint16(len(folders)))
	le.PutUint16(b[28:], uint16(len(files)))
	var blocks []byte
	for _, f := range folders {
		b = le.AppendUint32(b, uint32(data+len(blocks)))
		b = le.AppendUint16(b, uint16(len(f.blocks)))
		b = le.AppendUint16(b, f.method)
		for _, k := range f.blocks {
			tail := le.AppendUint16(le.AppendUint16(nil, uint16(len(k.data))), uint16(k.size))
			blocks = le.AppendUint32(blocks, checksum(checksum(0, k.data), tail))
			blocks = append(append(blocks, tail...), k.data...)
		}
	}
	for _, f := range files {
		b = le.AppendUint32(b, uint32(f.size))
		b = le.AppendUint32(b, uint32(f.offset))
		b = le.AppendUint16(b, f.folder)
		b = le.AppendUint16(b, 0x5a21) // 2025-01-01
		b = le.AppendUint16(b, 0x6000) // 12:00:00
		b = le.AppendUint16(b, f.attributes)
		b = append(append(b, f.name...), 0)
	}
	b = append(b, blocks...)
	le.PutUint32(b[8:], uint32(len(b)))
	return b
}

// stored splits content into blocks of at most n bytes.
func stored(content []byte, n int) folder {
	f := folder{}
	for len(content) > 0 {
		k := min(n, len(content))
		f.blocks = append(f.blocks, block{content[:k], k})
		content = content[k:]
	}
	return f
}

func mszip(content []byte) block {
	data, err := flate.Compress([]byte("CK"), content, 6)
	if err != nil {
		panic(err)
	}
	return block{data, len(content)}
}

// repeat is an MSZIP block whose only content is a match of 10 bytes at
// distance 10, so it can be decoded only with the history of the folder: a
// final block of the fixed codes (RFC 1951 3.2.6).
func repeat() block {
	var bits, n uint32
	out := []byte("CK")
	put := func(v, count uint32) { // least significant bit first
		bits |= v << n
		for n += count; n >= 8; n -= 8 {
			out = append(out, byte(bits))
			bits >>= 8
		}
	}
	code := func(v, count uint32) { // a Huffman code, most significant bit first
		for i := int(count) - 1; i >= 0; i-- {
			put(v>>i&1, 1)
		}
	}
	put(1, 1)  // final
	put(1, 2)  // fixed
	code(8, 7) // symbol 264: length 10
	code(6, 5) // distance symbol 6: 9 and 2 bits
	put(1, 2)  // distance 10
	code(0, 7) // end of block
	put(0, 7)
	return block{out, 10}
}

// lzxFrame is an LZX stream of one uncompressed block that holds content, at
// most 32768 bytes of even length.
func lzxFrame(content []byte, first bool) block {
	// Block type 3 and a 24-bit size, after the stream's translation bit of 0
	// in the first frame, padded to 32 bits.
	n := uint32(len(content))
	head := uint32(3)<<29 | n<<5
	if first {
		head >>= 1
	}
	b := le.AppendUint16(le.AppendUint16(nil, uint16(head>>16)), uint16(head))
	for range 3 {
		b = le.AppendUint32(b, 1)
	}
	return block{append(b, content...), len(content)}
}
