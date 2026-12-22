package bzip2

// The format's block check: CRC-32 with polynomial 0x04C11DB7 taken most
// significant bit first, which hash/crc32 does not offer.

var crcTables = makeCRCTables()

func makeCRCTables() *[8][256]uint32 {
	t := new([8][256]uint32)
	for i := range 256 {
		c := uint32(i) << 24
		for range 8 {
			c = c<<1 ^ 0x04C11DB7&uint32(int32(c)>>31)
		}
		t[0][i] = c
	}
	for k := 1; k < 8; k++ {
		for i := range 256 {
			c := t[k-1][i]
			t[k][i] = c<<8 ^ t[0][c>>24]
		}
	}
	return t
}

// updateCRC adds p to a running CRC, which starts at crcInit and is
// complemented when complete.
func updateCRC(c uint32, p []byte) uint32 {
	t := crcTables
	for len(p) >= 8 {
		c ^= uint32(p[0])<<24 | uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
		c = t[7][c>>24] ^ t[6][c>>16&0xff] ^ t[5][c>>8&0xff] ^ t[4][c&0xff] ^
			t[3][p[4]] ^ t[2][p[5]] ^ t[1][p[6]] ^ t[0][p[7]]
		p = p[8:]
	}
	for _, b := range p {
		c = c<<8 ^ t[0][byte(c>>24)^b]
	}
	return c
}

const crcInit = ^uint32(0)

// combineCRC folds the CRC of the next block into the CRC of a stream.
func combineCRC(stream, block uint32) uint32 {
	return stream<<1 | stream>>31 ^ block
}

// The stream and block markers.
const (
	blockMagic = 0x314159265359
	endMagic   = 0x177245385090
)

const (
	blockUnit    = 100000 // block size per level
	groupSize    = 50     // symbols coded with one table
	maxTables    = 6
	maxSymbols   = 258   // two run symbols, 255 move-to-front positions, end of block
	maxSelectors = 18002 // the most a largest block can use
	maxCodeLen   = 20
)
