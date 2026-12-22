package rar_test

import (
	"encoding/binary"
	"hash/crc32"
)

var le = binary.LittleEndian

const signature = "Rar!\x1a\x07\x01\x00"

// vints appends variable length integers.
func vints(b []byte, v ...uint64) []byte {
	for _, x := range v {
		b = binary.AppendUvarint(b, x) // the same encoding
	}
	return b
}

// header frames a header: type, flags, the sizes, fields and extra records.
func header(kind, flags uint64, data int, body []byte, records ...[]byte) []byte {
	var extra []byte
	for _, r := range records {
		extra = append(vints(extra, uint64(len(r))), r...)
	}
	if len(extra) > 0 {
		flags |= 1
	}
	if data >= 0 {
		flags |= 2
	}
	h := vints(nil, kind, flags)
	if len(extra) > 0 {
		h = vints(h, uint64(len(extra)))
	}
	if data >= 0 {
		h = vints(h, uint64(data))
	}
	h = append(append(h, body...), extra...)
	h = append(vints(nil, uint64(len(h))), h...)
	return append(le.AppendUint32(nil, crc32.ChecksumIEEE(h)), h...)
}

type file struct {
	name    string
	data    string
	flags   uint64 // common header flags
	dir     bool
	unix    bool
	mode    uint64
	method  uint64
	size    int // unpacked, if not the data's
	crc     uint32
	records [][]byte
	kind    uint64 // 2, or 3 for a service header
}

func (f file) bytes() []byte {
	fileFlags := uint64(4)
	if f.dir {
		fileFlags = 1
	}
	size := max(f.size, len(f.data))
	body := vints(nil, fileFlags|2, uint64(size), f.mode)
	body = le.AppendUint32(body, 1735732800) // 2025-01-01 12:00:00
	if !f.dir {
		crc := f.crc
		if crc == 0 {
			crc = crc32.ChecksumIEEE([]byte(f.data))
		}
		body = le.AppendUint32(body, crc)
	}
	host := uint64(0)
	if f.unix {
		host = 1
	}
	body = vints(body, f.method<<7, host, uint64(len(f.name)))
	kind := max(f.kind, 2)
	return append(header(kind, f.flags, len(f.data), append(body, f.name...), f.records...), f.data...)
}

func mainBlock(flags uint64, number int) []byte {
	body := vints(nil, flags)
	if flags&2 != 0 {
		body = vints(body, uint64(number))
	}
	return header(1, 0, -1, body)
}

func endBlock(flags uint64) []byte { return header(5, 0, -1, vints(nil, flags)) }

// archive assembles a single volume.
func archive(files ...file) []byte {
	b := append([]byte(signature), mainBlock(0, 0)...)
	for _, f := range files {
		b = append(b, f.bytes()...)
	}
	return append(b, endBlock(0)...)
}

// split cuts content into a volume set, one part of at most n bytes in each.
func split(name, content string, n int, after ...file) (volumes [][]byte) {
	whole := content
	for number := 0; number == 0 || len(content) > 0; number++ {
		part := content[:min(n, len(content))]
		content = content[len(part):]
		f := file{name: name, data: part, size: len(whole)}
		if number > 0 {
			f.flags |= 0x08
		}
		archiveFlags := uint64(1)
		if number > 0 {
			archiveFlags |= 2
		}
		var end uint64
		if len(content) > 0 {
			f.flags |= 0x10
			end = 1
		} else {
			f.crc = crc32.ChecksumIEEE([]byte(whole))
		}
		b := append([]byte(signature), mainBlock(archiveFlags, number)...)
		b = append(b, f.bytes()...)
		if len(content) == 0 {
			for _, g := range after {
				b = append(b, g.bytes()...)
			}
		}
		volumes = append(volumes, append(b, endBlock(end)...))
	}
	return volumes
}
