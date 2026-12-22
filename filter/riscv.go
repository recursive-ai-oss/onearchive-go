package filter

import "encoding/binary"

// The xz format lists the RISC-V filter without describing it. What follows was
// determined from the output of the xz tool on hand-made instruction sequences.
//
// "jal" with link register x1 or x5 has its target made absolute and stored in
// big-endian bit order. "auipc" followed by an instruction that reads the
// register it wrote is one address in two halves; the pair is stored as
// "auipc x2", which compilers do not emit, holding the low 20 bits of the
// second instruction, and the absolute address, big-endian. An "auipc x2" that
// already looks like that is stored as such a pair read backwards, so that the
// transform can be undone.
func riscv(b []byte, pos uint32, encode bool) int {
	i := 0
	for i+8 <= len(b) {
		s := b[i : i+8 : i+8]
		pc := pos + uint32(i)
		switch {
		case s[0] == 0xEF && s[1]&0x0D == 0:
			w := binary.LittleEndian.Uint32(s)
			if encode {
				off := w>>31<<20 | w>>21&0x3FF<<1 | w>>20&1<<11 | w>>12&0xFF<<12
				t := off + pc
				s[1] = s[1]&0x0F | byte(t>>13)&0xF0
				s[2], s[3] = byte(t>>9), byte(t>>1)
			} else {
				off := uint32(s[1]&0xF0)<<13 | uint32(s[2])<<9 | uint32(s[3])<<1
				off -= pc
				w = w&0xFFF | off>>20&1<<31 | off>>1&0x3FF<<21 | off>>11&1<<20 | off>>12&0xFF<<12
				binary.LittleEndian.PutUint32(s, w)
			}
			i += 4
		case s[0]&0x7F == 0x17:
			w := binary.LittleEndian.Uint32(s)
			next := binary.LittleEndian.Uint32(s[4:])
			rd := w >> 7 & 31
			var first, second uint32
			switch {
			case rd != 0 && rd != 2:
				// The next instruction is 32 bits long and its first source is rd.
				if (w<<8^(next-3))&0xF8003 != 0 {
					i += 6
					continue
				}
				if encode {
					first = 0x117 | next<<12
					second = w&0xFFFFF000 + uint32(int32(next)>>20)
					binary.BigEndian.PutUint32(s[4:], second+pc)
					binary.LittleEndian.PutUint32(s, first)
					i += 8
					continue
				}
				first = 0x117 | next<<12
				second = w&0xFFFFF000 | next>>20
			case rd == 2 && w&0x3000 == 0x3000 && w>>27&^2 != 0:
				r := w >> 27
				if encode {
					first = 0x17 | r<<7 | next&0xFFFFF000
					second = w>>12 | next<<20
				} else {
					addr := binary.BigEndian.Uint32(s[4:]) - pc
					first = 0x17 | r<<7 | (addr+0x800)&0xFFFFF000
					second = w>>12 | addr<<20
				}
			default:
				i += 4
				continue
			}
			binary.LittleEndian.PutUint32(s, first)
			binary.LittleEndian.PutUint32(s[4:], second)
			i += 8
		default:
			i += 2
		}
	}
	return i
}
