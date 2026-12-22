package filter

import "encoding/binary"

// x86 converts the 32-bit operands of CALL (E8) and JMP (E9) whose top byte is
// 00 or FF, that is, targets less than 16 MiB away.
//
// An opcode that is left alone may sit just before another, whose operand then
// overlaps its own. The decoder must reach the same decisions from converted
// data, so the three bytes before a candidate are remembered: with two opcodes
// left alone among them the candidate is left alone too, and with one, the
// conversion never turns that opcode's top byte into or out of 00 or FF.
func (f *Branch) x86(b []byte) int {
	mask, at := f.mask, 0 // bit d-1 of mask: an opcode was left alone at at-d
	i := 0
	for i+5 <= len(b) {
		if b[i]&0xFE != 0xE8 {
			i++
			continue
		}
		if i-at < 3 {
			mask = mask << (i - at) & 7
		} else {
			mask = 0
		}
		at = i
		d := 0 // distance of the single opcode left alone, 0 if none
		switch mask {
		case 1:
			d = 1
		case 2:
			d = 2
		case 4:
			d = 3
		}
		op := b[i+1 : i+5 : i+5]
		if (mask == 0 || d != 0 && !isSign(b[i+4-d])) && isSign(op[3]) {
			ip := f.pos + uint32(i) + 5
			v := binary.LittleEndian.Uint32(op)
			r := relocate(v, ip, f.encode)
			if d != 0 {
				// The other opcode's top byte is byte 3-d of this operand.
				shift := 8 * (3 - d)
				for isSign(byte(r >> shift)) {
					r = relocate(r^(1<<(shift+8)-1), ip, f.encode)
				}
			}
			r = r&0x00FFFFFF | -(r>>24&1)<<24
			binary.LittleEndian.PutUint32(op, r)
			i += 5
			mask, at = 0, i
			continue
		}
		mask = (mask<<1 | 1) & 7
		i++
		at = i
	}
	if i-at < 3 {
		f.mask = mask << (i - at) & 7
	} else {
		f.mask = 0
	}
	return i
}

// isSign reports whether c is the top byte of a small signed number.
func isSign(c byte) bool { return c == 0x00 || c == 0xFF }
