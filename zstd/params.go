package zstd

import "math/bits"

// Compression levels, numbered as the zstd tool numbers them. A negative level
// -n trades size for speed as --fast=n does.
const (
	DefaultLevel = 3
	MinLevel     = -maxBlockSize
	MaxLevel     = 22
)

type strategy uint8

const (
	stFast strategy = iota
	stDoubleFast
	stGreedy
	stLazy
	stLazy2
	stBTLazy2
	stBTOpt
	stBTUltra
	stBTUltra2
)

// params is what a level means for a source of some size.
type params struct {
	windowLog, chainLog, hashLog, searchLog, minMatch uint8
	target                                            int
	strategy                                          strategy
	rawLiterals                                       bool
}

// levelTable holds, for sources over 256 KiB or of unknown size, up to 256 KiB,
// up to 128 KiB and up to 16 KiB, the parameters of the negative levels (row 0)
// and of levels 1 to 22: window log, chain log, hash log, search log, minimum
// match, target length, strategy. They are what zstd reports with
// --show-default-cparams.
var levelTable = [4][MaxLevel + 1]struct {
	w, c, h, s, m uint8
	t             uint16
	st            strategy
}{
	{
		{19, 12, 13, 1, 6, 0, 0}, {19, 13, 14, 1, 7, 0, 0}, {20, 15, 16, 1, 6, 0, 0}, {21, 16, 17, 1, 5, 0, 1},
		{21, 18, 18, 1, 5, 0, 1}, {21, 18, 19, 3, 5, 2, 2}, {21, 18, 19, 3, 5, 4, 3}, {21, 19, 20, 4, 5, 8, 3},
		{21, 19, 20, 4, 5, 16, 4}, {22, 20, 21, 4, 5, 16, 4}, {22, 21, 22, 5, 5, 16, 4}, {22, 21, 22, 6, 5, 16, 4},
		{22, 22, 23, 6, 5, 32, 4}, {22, 22, 22, 4, 5, 32, 5}, {22, 22, 23, 5, 5, 32, 5}, {22, 23, 23, 6, 5, 32, 5},
		{22, 22, 22, 5, 5, 48, 6}, {23, 23, 22, 5, 4, 64, 6}, {23, 23, 22, 6, 3, 64, 7}, {23, 24, 22, 7, 3, 256, 8},
		{25, 25, 23, 7, 3, 256, 8}, {26, 26, 24, 7, 3, 512, 8}, {27, 27, 25, 9, 3, 999, 8},
	},
	{
		{18, 12, 13, 1, 5, 0, 0}, {18, 13, 14, 1, 6, 0, 0}, {18, 14, 14, 1, 5, 0, 1}, {18, 16, 16, 1, 4, 0, 1},
		{18, 16, 17, 3, 5, 2, 2}, {18, 17, 18, 5, 5, 2, 2}, {18, 18, 19, 3, 5, 4, 3}, {18, 18, 19, 4, 4, 4, 3},
		{18, 18, 19, 4, 4, 8, 4}, {18, 18, 19, 5, 4, 8, 4}, {18, 18, 19, 6, 4, 8, 4}, {18, 18, 19, 5, 4, 12, 5},
		{18, 19, 19, 7, 4, 12, 5}, {18, 18, 19, 4, 4, 16, 6}, {18, 18, 19, 4, 3, 32, 6}, {18, 18, 19, 6, 3, 128, 6},
		{18, 19, 19, 6, 3, 128, 7}, {18, 19, 19, 8, 3, 256, 7}, {18, 19, 19, 6, 3, 128, 8}, {18, 19, 19, 8, 3, 256, 8},
		{18, 19, 19, 10, 3, 512, 8}, {18, 19, 19, 12, 3, 512, 8}, {18, 19, 19, 13, 3, 999, 8},
	},
	{
		{17, 12, 12, 1, 5, 0, 0}, {17, 12, 13, 1, 6, 0, 0}, {17, 13, 15, 1, 5, 0, 0}, {17, 15, 16, 2, 5, 0, 1},
		{17, 17, 17, 2, 4, 0, 1}, {17, 16, 17, 3, 4, 2, 2}, {17, 16, 17, 3, 4, 4, 3}, {17, 16, 17, 3, 4, 8, 4},
		{17, 16, 17, 4, 4, 8, 4}, {17, 16, 17, 5, 4, 8, 4}, {17, 16, 17, 6, 4, 8, 4}, {17, 17, 17, 5, 4, 8, 5},
		{17, 18, 17, 7, 4, 12, 5}, {17, 18, 17, 3, 4, 12, 6}, {17, 18, 17, 4, 3, 32, 6}, {17, 18, 17, 6, 3, 256, 6},
		{17, 18, 17, 6, 3, 128, 7}, {17, 18, 17, 8, 3, 256, 7}, {17, 18, 17, 10, 3, 512, 7}, {17, 18, 17, 5, 3, 256, 8},
		{17, 18, 17, 7, 3, 512, 8}, {17, 18, 17, 9, 3, 512, 8}, {17, 18, 17, 11, 3, 999, 8},
	},
	{
		{14, 12, 13, 1, 5, 0, 0}, {14, 14, 15, 1, 5, 0, 0}, {14, 14, 15, 1, 4, 0, 0}, {14, 14, 15, 2, 4, 0, 1},
		{14, 14, 14, 4, 4, 2, 2}, {14, 14, 14, 3, 4, 4, 3}, {14, 14, 14, 4, 4, 8, 4}, {14, 14, 14, 6, 4, 8, 4},
		{14, 14, 14, 8, 4, 8, 4}, {14, 15, 14, 5, 4, 8, 5}, {14, 15, 14, 9, 4, 8, 5}, {14, 15, 14, 3, 4, 12, 6},
		{14, 15, 14, 4, 3, 24, 6}, {14, 15, 14, 5, 3, 32, 7}, {14, 15, 15, 6, 3, 64, 7}, {14, 15, 15, 7, 3, 256, 7},
		{14, 15, 15, 5, 3, 48, 8}, {14, 15, 15, 6, 3, 128, 8}, {14, 15, 15, 7, 3, 256, 8}, {14, 15, 15, 8, 3, 256, 8},
		{14, 15, 15, 8, 3, 512, 8}, {14, 15, 15, 9, 3, 512, 8}, {14, 15, 15, 10, 3, 999, 8},
	},
}

// levelParams returns the parameters of level for a source of size bytes, -1 if
// unknown, dictionary included. windowLog, if not 0, replaces the level's.
func levelParams(level int, size int64, windowLog int) params {
	if level == 0 {
		level = DefaultLevel
	}
	class := 0
	switch {
	case size < 0 || size > 256<<10:
	case size > 128<<10:
		class = 1
	case size > 16<<10:
		class = 2
	default:
		class = 3
	}
	e := levelTable[class][max(level, 0)]
	p := params{e.w, e.c, e.h, e.s, e.m, int(e.t), e.st, false}
	if level < 0 {
		p.target, p.rawLiterals = -level, true
	}
	if size >= 0 && size < 1<<p.windowLog {
		p.windowLog = uint8(max(10, bits.Len64(uint64(max(size-1, 0)))))
	}
	if windowLog != 0 {
		p.windowLog = uint8(windowLog)
	}
	p.hashLog = min(p.hashLog, p.windowLog+1)
	if p.strategy >= stBTLazy2 {
		p.chainLog = min(p.chainLog, p.windowLog+1)
	} else {
		p.chainLog = min(p.chainLog, p.windowLog)
	}
	return p
}
