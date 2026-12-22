package ppmd

// memory returns a cleared block for a model of size bytes, reusing m if it is
// the right length. The first bytes are padding, so that the units, which end
// with the block, start on a multiple of four.
func memory(m block, size uint32) block {
	n := int(size) + int(-size&3)
	if len(m) == n {
		clear(m)
		return m
	}
	return make(block, n)
}
