package zip_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
)

// testEntry describes one entry of an archive laid out by build.
type testEntry struct {
	name       string
	data       []byte
	method     uint16 // 0, or 8 for stored Deflate blocks
	flags      uint16
	extra      []byte
	attrs      uint32
	size       *uint32 // declared instead of the true size
	descriptor bool    // sizes and CRC-32 follow the data
}

// deflateStored wraps data in stored blocks (RFC 1951 3.2.4).
func deflateStored(data []byte) []byte {
	var out []byte
	for {
		n := min(len(data), 0xffff)
		final := byte(0)
		if n == len(data) {
			final = 1
		}
		out = append(out, final, byte(n), byte(n>>8), byte(^n), byte(^n>>8))
		out = append(out, data[:n]...)
		if data = data[n:]; final == 1 {
			return out
		}
	}
}

func u16(b []byte, v ...uint16) []byte {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint16(b, x)
	}
	return b
}

func u32(b []byte, v ...uint32) []byte {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return b
}

// build lays out an archive (APPNOTE 4.3).
func build(comment string, entries ...testEntry) []byte {
	var out, dir bytes.Buffer
	for _, e := range entries {
		stored := e.data
		if e.method == 8 {
			stored = deflateStored(e.data)
		}
		crc, csize, size := crc32.ChecksumIEEE(e.data), uint32(len(stored)), uint32(len(e.data))
		if e.size != nil {
			size = *e.size
		}
		flags := e.flags
		if e.descriptor {
			flags |= 8
		}
		offset := uint32(out.Len())
		h := u16(u32(nil, 0x04034b50), 20, flags, e.method, 0x6000, 0x5864)
		if e.descriptor {
			if e.method == 0 {
				h = u32(h, 0, csize, size)
			} else {
				h = u32(h, 0, 0, 0)
			}
		} else {
			h = u32(h, crc, csize, size)
		}
		h = u16(h, uint16(len(e.name)), uint16(len(e.extra)))
		out.Write(h)
		out.WriteString(e.name)
		out.Write(e.extra)
		out.Write(stored)
		if e.descriptor {
			out.Write(u32(nil, 0x08074b50, crc, csize, size))
		}
		c := u16(u32(nil, 0x02014b50), 3<<8|63, 20, flags, e.method, 0x6000, 0x5864)
		c = u32(c, crc, csize, size)
		c = u16(c, uint16(len(e.name)), uint16(len(e.extra)), 0, 0, 0)
		c = u32(c, e.attrs, offset)
		dir.Write(c)
		dir.WriteString(e.name)
		dir.Write(e.extra)
	}
	start := uint32(out.Len())
	out.Write(dir.Bytes())
	n := uint16(len(entries))
	end := u16(u32(nil, 0x06054b50), 0, 0, n, n)
	end = u32(end, uint32(dir.Len()), start)
	out.Write(u16(end, uint16(len(comment))))
	out.WriteString(comment)
	return out.Bytes()
}
