package filter

import (
	"encoding/binary"
	"math/rand"
)

// gen makes n bytes rich in the instructions that the converter of a looks for.
func gen(r *rand.Rand, a Arch, n int) []byte {
	b := make([]byte, 0, n+32)
	le := binary.LittleEndian
	be := binary.BigEndian
	for len(b) < n {
		if r.Intn(5) == 0 {
			for range r.Intn(8) + 1 {
				b = append(b, byte(r.Intn(256)))
			}
			if a != X86 && a != RISCV {
				for len(b)%4 != 0 {
					b = append(b, 0)
				}
			}
			continue
		}
		x := r.Uint32()
		switch a {
		case X86:
			for range r.Intn(12) + 1 {
				b = append(b, []byte{0xE8, 0xE9, 0, 0xFF, 0xE8, byte(x)}[r.Intn(6)])
			}
		case PowerPC:
			b = be.AppendUint32(b, x&[]uint32{0x03FFFFFF, 0xFFFFFFFF, 0x0FFFFFFF}[r.Intn(3)]|0x48000001&-uint32(r.Intn(2)))
		case ARM:
			if r.Intn(2) == 0 {
				x = x&0xFFFFFF | 0xEB000000
			}
			b = le.AppendUint32(b, x)
		case ARMThumb:
			h := uint16(x)
			if r.Intn(3) != 0 {
				h = h&0x07FF | []uint16{0xF000, 0xF800}[r.Intn(2)]
			}
			b = le.AppendUint16(b, h)
		case SPARC:
			x &= 0x3FFFFF | uint32(r.Intn(2))*0x3FFFFFFF
			x |= []uint32{0x40000000, 0x7FC00000, 0}[r.Intn(3)]
			b = be.AppendUint32(b, x)
		case ARM64:
			switch r.Intn(3) {
			case 0:
				x = x&0x03FFFFFF | []uint32{0x94000000, 0x14000000}[r.Intn(2)]
			case 1:
				x = x&^0x1F000000 | 0x10000000
				if r.Intn(2) == 0 { // near the range limit
					v := uint32([]int{0x20000, -0x20000}[r.Intn(2)] + r.Intn(9) - 4)
					x = x&0x9000001F | v&3<<29 | v&0x1FFFFC<<3
					x |= 0x80000000
				}
			}
			b = le.AppendUint32(b, x)
		case IA64:
			var w [16]byte
			r.Read(w[:])
			if r.Intn(4) != 0 {
				w[0] = w[0]&0xE0 | byte(16+r.Intn(14))
			}
			for s := range 3 {
				bit := 5 + 41*s
				set := func(at int, v bool) {
					p := bit + at
					w[p/8] &^= 1 << (p % 8)
					if v {
						w[p/8] |= 1 << (p % 8)
					}
				}
				if r.Intn(3) != 0 {
					set(37, true)
					set(38, false)
					set(39, true)
					set(40, false)
				}
				if r.Intn(2) == 0 {
					set(9, false)
					set(10, false)
					set(11, false)
				}
			}
			b = append(b, w[:]...)
		case RISCV:
			rd := []uint32{0, 1, 2, 3, 5, 10, 2, 2, 31}[r.Intn(9)]
			switch r.Intn(4) {
			case 0:
				x = x&^0xFFF | rd<<7 | 0x6F
				b = le.AppendUint32(b, x)
			case 1, 2:
				x = x&^0xFFF | rd<<7 | 0x17
				if r.Intn(2) == 0 {
					x |= 0x3000
				}
				if r.Intn(3) == 0 {
					x = x&0x07FFFFFF | []uint32{0, 1, 2, 3, 5}[r.Intn(5)]<<27
				}
				y := r.Uint32()
				if r.Intn(3) != 0 {
					y = y&^(31<<15) | rd<<15 | 3
				}
				b = le.AppendUint32(le.AppendUint32(b, x), y)
			default:
				b = le.AppendUint16(b, uint16(x))
			}
		}
	}
	return b[:n]
}
