package filter

import "encoding/binary"

// powerPC converts "bl": opcode 18 with AA=0 and LK=1, a 24-bit word offset.
func powerPC(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+4 <= len(b); i += 4 {
		w := binary.BigEndian.Uint32(b[i:])
		if w&0xFC000003 != 0x48000001 {
			continue
		}
		t := relocate(w&0x03FFFFFC, pos+uint32(i), encode)
		binary.BigEndian.PutUint32(b[i:], 0x48000001|t&0x03FFFFFC)
	}
	return i
}

// arm converts "BL" with the "always" condition: a 24-bit word offset from the
// address of the instruction plus 8.
func arm(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+4 <= len(b); i += 4 {
		w := binary.LittleEndian.Uint32(b[i:])
		if w>>24 != 0xEB {
			continue
		}
		t := relocate(w<<2, pos+uint32(i)+8, encode)
		binary.LittleEndian.PutUint32(b[i:], 0xEB000000|t>>2&0x00FFFFFF)
	}
	return i
}

// armThumb converts the two-halfword "BL": 11 bits of a halfword offset in
// each, high half first, from the address of the instruction plus 4.
func armThumb(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+4 <= len(b); i += 2 {
		if b[i+1]&0xF8 != 0xF0 || b[i+3]&0xF8 != 0xF8 {
			continue
		}
		s := b[i : i+4 : i+4]
		v := uint32(s[1]&7)<<19 | uint32(s[0])<<11 | uint32(s[3]&7)<<8 | uint32(s[2])
		t := relocate(v<<1, pos+uint32(i)+4, encode) >> 1
		s[0], s[1] = byte(t>>11), 0xF0|byte(t>>19)&7
		s[2], s[3] = byte(t), 0xF8|byte(t>>8)&7
		i += 2
	}
	return i
}

// sparc converts "call" whose displacement is within 16 MiB either way: the
// top 10 bits are 0100000000 or 0111111111.
func sparc(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+4 <= len(b); i += 4 {
		w := binary.BigEndian.Uint32(b[i:])
		if top := w >> 22; top != 0x100 && top != 0x1FF {
			continue
		}
		t := relocate(w<<2, pos+uint32(i), encode) >> 2
		t = 0x40000000 | -(t>>22&1)<<22&0x3FFFFFFF | t&0x3FFFFF
		binary.BigEndian.PutUint32(b[i:], t)
	}
	return i
}

// arm64 converts "BL", a 26-bit word offset, and "ADRP", a 21-bit offset in
// 4 KiB pages, the latter only within 512 MiB either way so that data which
// merely looks like it is mostly left alone.
func arm64(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+4 <= len(b); i += 4 {
		w := binary.LittleEndian.Uint32(b[i:])
		pc := pos + uint32(i)
		switch {
		case w>>26 == 0x25:
			t := relocate(w, pc>>2, encode)
			w = 0x94000000 | t&0x03FFFFFF
		case w&0x9F000000 == 0x90000000:
			v := w>>29&3 | w>>3&0x1FFFFC
			if (v+0x20000)&0x1C0000 != 0 {
				continue
			}
			t := relocate(v, pc>>12, encode)
			w = w&0x9000001F | t&3<<29 | t&0x3FFFC<<3 | -(t&0x20000)&0xE00000
		default:
			continue
		}
		binary.LittleEndian.PutUint32(b[i:], w)
	}
	return i
}

// ia64Branches has, for each bundle template, the slots that hold branch
// instructions, as bits.
var ia64Branches = [32]uint8{
	0x10: 4, 0x11: 4, 0x12: 6, 0x13: 6, 0x16: 7, 0x17: 7,
	0x18: 4, 0x19: 4, 0x1C: 4, 0x1D: 4,
}

// ia64 converts IP-relative calls in the 41-bit slots of 16-byte bundles: a
// 21-bit offset in bundles.
func ia64(b []byte, pos uint32, encode bool) int {
	i := 0
	for ; i+16 <= len(b); i += 16 {
		slots := ia64Branches[b[i]&0x1F]
		for slot := range 3 {
			if slots>>slot&1 == 0 {
				continue
			}
			bit := 5 + 41*slot
			p := b[i+bit/8:][:6]
			v := uint64(binary.LittleEndian.Uint32(p)) | uint64(binary.LittleEndian.Uint16(p[4:]))<<32
			in := v >> (bit % 8)
			if in>>37&0xF != 5 || in>>9&7 != 0 {
				continue
			}
			t := uint32(in>>13)&0xFFFFF | uint32(in>>36&1)<<20
			t = relocate(t<<4, pos+uint32(i), encode) >> 4
			in &^= 0x8FFFFF << 13
			in |= uint64(t&0xFFFFF)<<13 | uint64(t&0x100000)<<16
			v = v&(1<<(bit%8)-1) | in<<(bit%8)
			binary.LittleEndian.PutUint32(p, uint32(v))
			binary.LittleEndian.PutUint16(p[4:], uint16(v>>32))
		}
	}
	return i
}
