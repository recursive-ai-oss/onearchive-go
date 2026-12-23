package lzx

import (
	"errors"
	"strconv"

	"recursiveai.org/go/onearchive/internal/core"
)

// MaxFooterBits is the most bits that follow a position slot.
const MaxFooterBits = 17

// PositionSlots returns the number of position slots of a window of
// 1<<windowBits bytes ([MS-PATCH] 2.1.6). A windowBits outside MinWindowBits to
// MaxWindowBits is an error.
func PositionSlots(windowBits int) (int, error) {
	if windowBits < MinWindowBits || windowBits > MaxWindowBits {
		return 0, core.Invalid(errors.New("lzx: window bits " + strconv.Itoa(windowBits) + " are outside 15 to 21"))
	}
	return positionSlots[windowBits-MinWindowBits], nil
}

// PositionSlot returns the first formatted offset of a position slot and the
// number of footer bits added to it ([MS-PATCH] 2.6.2). ok is false for a slot
// that no window has: below 0, or from 50 up.
func PositionSlot(slot int) (base uint32, footer int, ok bool) {
	if slot < 0 || slot >= maxSlots {
		return 0, 0, false
	}
	return slotBase[slot], int(footerBits[slot]), true
}
