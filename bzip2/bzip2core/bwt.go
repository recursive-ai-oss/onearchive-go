package bzip2core

import "errors"

// LinkRows prepares the inverse of the block sort in place. The low byte of
// each element of v holds the last column of the sorted rotations, and the
// rest is zero; LinkRows adds above it the row that follows. The block is then
// read from the row of the block itself, origin:
//
//	row := v[origin] >> 8
//	for i := range block {
//		block[i] = byte(v[row])
//		row = v[row] >> 8
//	}
//
// Rows above MaxSortSize do not fit: a longer v gives a wrong result.
func LinkRows(v []uint32) {
	// The rows that end in a byte, in order, are followed by the rows that
	// start with it, in order.
	var at [256]uint32
	for _, w := range v {
		at[byte(w)]++
	}
	var sum uint32
	for c, n := range at {
		at[c] = sum
		sum += n
	}
	for i := range v {
		c := byte(v[i])
		v[at[c]] |= uint32(i) << 8
		at[c]++
	}
}

// Inverse writes to block what the block sort turned into column and origin.
// block must be as long as column, which must have from 1 to MaxSortSize
// bytes, and origin must be a row of it. It allocates 4 bytes per byte.
func Inverse(block, column []byte, origin int) error {
	n := len(column)
	if n == 0 || n > MaxSortSize || len(block) != n {
		return errors.New("bzip2core: the column must have 1 to 1<<24 bytes and the block the same")
	}
	if origin < 0 || origin >= n {
		return invalid("an original row inside the block")
	}
	v := make([]uint32, n)
	for i, c := range column {
		v[i] = uint32(c)
	}
	LinkRows(v)
	row := v[origin] >> 8
	for i := range block {
		w := v[row]
		block[i] = byte(w)
		row = w >> 8
	}
	return nil
}
