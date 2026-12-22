package sevenzip

import "encoding/binary"

// detectFilter picks the branch converter for the start of an ELF or PE file.
func detectFilter(b []byte) Filter {
	switch {
	case len(b) >= 20 && string(b[:4]) == "\x7fELF":
		// e_ident[EI_DATA] gives the byte order; e_machine is at 18.
		switch b[5] {
		case 1:
			switch binary.LittleEndian.Uint16(b[18:]) {
			case 3, 62:
				return FilterX86
			case 40:
				return FilterARM
			case 183:
				return FilterARM64
			case 243:
				return FilterRISCV
			case 50:
				return FilterIA64
			}
		case 2:
			switch binary.BigEndian.Uint16(b[18:]) {
			case 20, 21:
				return FilterPowerPC
			case 2, 43:
				return FilterSPARC
			}
		}
	case len(b) >= 64 && string(b[:2]) == "MZ":
		// The PE header's offset is at 0x3C; the machine follows the signature.
		at := int64(binary.LittleEndian.Uint32(b[0x3C:]))
		if at > int64(len(b))-6 || string(b[at:at+4]) != "PE\x00\x00" {
			break
		}
		switch binary.LittleEndian.Uint16(b[at+4:]) {
		case 0x014C, 0x8664:
			return FilterX86
		case 0x01C0:
			return FilterARM
		case 0x01C2, 0x01C4:
			return FilterARMThumb
		case 0xAA64:
			return FilterARM64
		}
	}
	return FilterNone
}
