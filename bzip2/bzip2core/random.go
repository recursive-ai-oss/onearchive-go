package bzip2core

// Old streams could mark a block as randomised: bytes of it at fixed distances
// have their low bit flipped before the block sort.

// FirstFlip is the position of the first byte a randomised block flips.
var FirstFlip = int(randomGaps[0]) - 2

// FlipGap returns the distance from flip k, the first being flip 0, to the
// next one. The schedule repeats every 512 flips. k must not be negative.
func FlipGap(k int) int { return int(randomGaps[(uint(k)+1)&511]) }

// Randomize flips the bytes of block, the first-stage bytes of one block, that
// a randomised block flips. Doing it twice restores them.
func Randomize(block []byte) {
	for at, k := FirstFlip, 0; at < len(block); k++ {
		block[at] ^= 1
		at += FlipGap(k)
	}
}
