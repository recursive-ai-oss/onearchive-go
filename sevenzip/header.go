package sevenzip

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"math/bits"

	"recursiveai.org/go/onearchive/lzma"
)

// appendNumber appends a UINT64 in the variable-length form.
func appendNumber(b []byte, v uint64) []byte {
	// n further bytes hold 8n bits, and the first byte 7-n more.
	n := 0
	for n < 8 && bits.Len64(v) > 7*(n+1) {
		n++
	}
	first := byte(0xFF << (8 - n))
	if n < 8 {
		first |= byte(v >> (8 * n))
	}
	b = append(b, first)
	for i := range n {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

func appendBits(b []byte, v []bool) []byte {
	var c byte
	for i, set := range v {
		if set {
			c |= 0x80 >> (i % 8)
		}
		if i%8 == 7 {
			b, c = append(b, c), 0
		}
	}
	if len(v)%8 != 0 {
		b = append(b, c)
	}
	return b
}

// appendFolder appends a folder record. The coders form a chain: each reads
// what the one before produces, and the first reads the packed stream.
func appendFolder(b []byte, coders []Coder) []byte {
	b = appendNumber(b, uint64(len(coders)))
	for _, c := range coders {
		id := c.Method.appendID(nil)
		flags := byte(len(id))
		if c.Properties != nil {
			flags |= 0x20
		}
		b = append(append(b, flags), id...)
		if c.Properties != nil {
			b = appendNumber(b, uint64(len(c.Properties)))
			b = append(b, c.Properties...)
		}
	}
	for i := 1; i < len(coders); i++ {
		b = appendNumber(appendNumber(b, uint64(i)), uint64(i-1))
	}
	return b
}

// appendPackAndUnpack appends PackInfo and CodersInfo; crc is the CRC of the one
// folder of an encoded header, or nil.
func appendPackAndUnpack(b []byte, packPos int64, packs []int64, folders []wfolder, crc *uint32) []byte {
	b = append(b, idPackInfo)
	b = appendNumber(appendNumber(b, uint64(packPos)), uint64(len(packs)))
	b = append(b, idSize)
	for _, n := range packs {
		b = appendNumber(b, uint64(n))
	}
	b = append(b, idEnd, idUnpackInfo, idFolder)
	b = append(appendNumber(b, uint64(len(folders))), 0)
	for i := range folders {
		b = appendFolder(b, folders[i].coders)
	}
	b = append(b, idCodersUnpackSize)
	for i := range folders {
		for _, n := range folders[i].unpack {
			b = appendNumber(b, uint64(n))
		}
	}
	if crc != nil {
		b = append(b, idCRC, 1)
		b = binary.LittleEndian.AppendUint32(b, *crc)
	}
	return append(b, idEnd)
}

// header builds the plain Header record.
func (w *Writer) header() []byte {
	b := []byte{idHeader}
	if len(w.folders) > 0 {
		b = append(b, idMainStreamsInfo)
		b = appendPackAndUnpack(b, 0, w.packs, w.folders, nil)
		b = append(b, idSubStreamsInfo)
		one, two := true, false
		for i := range w.folders {
			one = one && len(w.folders[i].sizes) == 1
			two = two || len(w.folders[i].sizes) > 1
		}
		if !one {
			b = append(b, idNumUnpackStream)
			for i := range w.folders {
				b = appendNumber(b, uint64(len(w.folders[i].sizes)))
			}
		}
		if two {
			b = append(b, idSize)
			for i := range w.folders {
				for _, n := range w.folders[i].sizes[:len(w.folders[i].sizes)-1] {
					b = appendNumber(b, uint64(n))
				}
			}
		}
		b = append(b, idCRC, 1)
		for i := range w.folders {
			for _, c := range w.folders[i].crcs {
				b = binary.LittleEndian.AppendUint32(b, c)
			}
		}
		b = append(b, idEnd, idEnd)
	}
	return append(w.appendFiles(b), idEnd)
}

func appendProperty(b []byte, id byte, data []byte) []byte {
	b = appendNumber(append(b, id), uint64(len(data)))
	return append(b, data...)
}

// appendFiles appends FilesInfo, its properties in the order 7-Zip writes them.
func (w *Writer) appendFiles(b []byte) []byte {
	n := len(w.files)
	b = appendNumber(append(b, idFilesInfo), uint64(n))
	empty := make([]bool, n)
	var emptyFile []bool
	any := false
	for i := range w.files {
		if f := &w.files[i]; f.empty {
			empty[i], any = true, true
			emptyFile = append(emptyFile, f.h.Type != TypeDir)
		}
	}
	if any {
		b = appendProperty(b, idEmptyStream, appendBits(nil, empty))
		for _, v := range emptyFile {
			if v {
				b = appendProperty(b, idEmptyFile, appendBits(nil, emptyFile))
				break
			}
		}
	}
	names := []byte{0}
	for i := range w.files {
		names = append(append(names, w.files[i].name...), 0, 0)
	}
	b = appendProperty(b, idName, names)

	column := func(b []byte, id byte, width int, get func(*wfile) (uint64, bool)) []byte {
		defined := make([]bool, n)
		var values []byte
		count := 0
		for i := range w.files {
			v, ok := get(&w.files[i])
			if !ok {
				continue
			}
			defined[i] = true
			count++
			var le [8]byte
			binary.LittleEndian.PutUint64(le[:], v)
			values = append(values, le[:width]...)
		}
		if count == 0 {
			return b
		}
		var data []byte
		if count == n {
			data = []byte{1}
		} else {
			data = appendBits([]byte{0}, defined)
		}
		data = append(append(data, 0), values...) // not external
		return appendProperty(b, id, data)
	}
	b = column(b, idCTime, 8, func(f *wfile) (uint64, bool) { return f.ctime, f.birth })
	b = column(b, idATime, 8, func(f *wfile) (uint64, bool) { return f.atime, f.a })
	b = column(b, idMTime, 8, func(f *wfile) (uint64, bool) { return f.mtime, f.m })
	b = column(b, idWinAttributes, 4, func(f *wfile) (uint64, bool) { return uint64(f.attributes), true })
	return append(b, idEnd)
}

const headerDictionary = 16 << 20

// encodeHeader compresses the header with LZMA, encrypting it if asked, writes
// it as a packed stream and returns the EncodedHeader record that points to it.
func (w *Writer) encodeHeader(header []byte, encrypt bool) ([]byte, error) {
	dict := uint32(min(len(header), headerDictionary))
	fit, err := lzma.DictionarySize(lzma.DictionaryProperty(max(dict, 4096)))
	if err != nil {
		return nil, err
	}
	packed, props, err := lzma.CompressRaw(nil, header, DefaultLevel, lzma.WithDictionarySize(fit))
	if err != nil {
		return nil, err
	}
	p, err := lzmaProperties(props)
	if err != nil {
		return nil, err
	}
	folder := wfolder{
		coders: []Coder{{Method: LZMA, Properties: p}},
		unpack: []int64{int64(len(header))},
	}
	if encrypt {
		var out bytes.Buffer
		coder, enc, err := w.cipher(&out)
		if err != nil {
			return nil, err
		}
		if _, err := enc.Write(packed); err != nil {
			return nil, err
		}
		if err := enc.finish(); err != nil {
			return nil, err
		}
		folder.coders = []Coder{coder, folder.coders[0]}
		folder.unpack = []int64{int64(len(packed)), int64(len(header))}
		packed = out.Bytes()
	}
	at := w.out.pos
	if _, err := w.out.Write(packed); err != nil {
		return nil, err
	}
	sum := crc32.ChecksumIEEE(header)
	record := appendPackAndUnpack([]byte{idEncodedHeader}, at, []int64{int64(len(packed))}, []wfolder{folder}, &sum)
	return append(record, idEnd), nil
}
