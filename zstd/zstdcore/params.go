package zstdcore

import (
	"errors"
	"math/bits"
	"strconv"

	"recursiveai.org/go/onearchive/internal/core"
)

// Compression levels, numbered as the zstd tool numbers them. A negative level
// -n trades size for speed as --fast=n does.
const (
	DefaultLevel = 3
	MinLevel     = -MaxBlockSize
	MaxLevel     = 22
)

// The window logs of the format that the match finder takes (RFC 8878
// 3.1.1.1.2 sets the least).
const (
	MinWindowLog = 10
	MaxWindowLog = 31
)

// Strategy is how a MatchFinder searches, from the fastest to the strongest.
type Strategy uint8

// The strategies.
const (
	Fast            Strategy = iota // one hash table, one candidate
	DoubleFast                      // a long and a short hash table
	Greedy                          // hash chains, the first good match
	Lazy                            // looks one position further
	Lazy2                           // looks two positions further
	BinaryTreeLazy2                 // Lazy2 over a binary tree
	Optimal                         // prices every way through a stretch
	Ultra                           // Optimal with the deeper settings of its levels
	Ultra2                          // Ultra, with the first block parsed twice
)

var strategyNames = [...]string{"fast", "double-fast", "greedy", "lazy", "lazy2", "binary-tree-lazy2", "optimal", "ultra", "ultra2"}

// String returns the name of s, such as "double-fast".
func (s Strategy) String() string {
	if int(s) < len(strategyNames) {
		return strategyNames[s]
	}
	return "strategy " + strconv.Itoa(int(s))
}

// Parameters are the settings of a MatchFinder. LevelParameters gives those of
// a level; a caller may change any of them.
type Parameters struct {
	WindowLog int // matches reach at most 1<<WindowLog bytes back: 10 to 31
	// ChainLog is the size of the chains, the tree or the short table: 6 to 30.
	ChainLog int
	// HashLog is the size of the hash table, 6 to 30. Greedy, Lazy and Lazy2
	// with a SearchLog of 4 or 5 have none: they keep the last 1<<SearchLog
	// positions of each hash in rows that fill 1<<ChainLog entries.
	HashLog   int
	SearchLog int // 1<<SearchLog candidates are examined: 0 to 30
	MinMatch  int // the bytes hashed, and so the shortest match sought: 3 to 7
	// TargetLength is the match length that ends an optimal parser's search.
	// With StoreLiterals the Fast strategy instead skips this many positions
	// at a time. 0 to 1<<17.
	TargetLength int
	Strategy     Strategy
	// StoreLiterals is set for the negative levels, which do not entropy code
	// literals: give it to BlockWriter.StoreLiterals.
	StoreLiterals bool
}

func (p *Parameters) valid() error {
	for _, f := range []struct {
		name           string
		v, least, most int
	}{
		{"window log", p.WindowLog, MinWindowLog, MaxWindowLog},
		{"chain log", p.ChainLog, 6, 30},
		{"hash log", p.HashLog, 6, 30},
		{"search log", p.SearchLog, 0, 30},
		{"minimum match", p.MinMatch, 3, 7},
		{"target length", p.TargetLength, 0, 1 << 17},
		{"strategy", int(p.Strategy), int(Fast), int(Ultra2)},
	} {
		if f.v < f.least || f.v > f.most {
			return core.Invalid(errors.New("zstdcore: " + f.name + " out of range: " + strconv.Itoa(f.v)))
		}
	}
	return nil
}

// levelTable holds, for sources over 256 KiB or of unknown size, up to 256 KiB,
// up to 128 KiB and up to 16 KiB, the parameters of the negative levels (row 0)
// and of levels 1 to 22: window log, chain log, hash log, search log, minimum
// match, target length, strategy. They are what zstd reports with
// --show-default-cparams, but that for long sources level 1 hashes 6 bytes,
// not 7, level 4 has tables twice the size and level 9 searches twice as many
// candidates.
var levelTable = [4][MaxLevel + 1]struct {
	w, c, h, s, m uint8
	t             uint16
	st            Strategy
}{
	{
		{19, 12, 13, 1, 6, 0, 0}, {19, 13, 14, 1, 6, 0, 0}, {20, 15, 16, 1, 6, 0, 0}, {21, 16, 17, 1, 5, 0, 1},
		{21, 19, 19, 1, 5, 0, 1}, {21, 18, 19, 3, 5, 2, 2}, {21, 18, 19, 3, 5, 4, 3}, {21, 19, 20, 4, 5, 8, 3},
		{21, 19, 20, 4, 5, 16, 4}, {22, 20, 21, 5, 5, 16, 4}, {22, 21, 22, 5, 5, 16, 4}, {22, 21, 22, 6, 5, 16, 4},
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

// LevelParameters returns the parameters of level, from MinLevel to MaxLevel
// with 0 meaning DefaultLevel, for content of size bytes, -1 if unknown. Count
// a dictionary's content in size. windowLog replaces the level's window log if
// it is not 0. A level or window log out of range is an error.
func LevelParameters(level int, size int64, windowLog int) (Parameters, error) {
	if level < MinLevel || level > MaxLevel {
		return Parameters{}, core.Invalid(errors.New("zstdcore: invalid compression level " + strconv.Itoa(level)))
	}
	if windowLog != 0 && (windowLog < MinWindowLog || windowLog > MaxWindowLog) {
		return Parameters{}, core.Invalid(errors.New("zstdcore: window log out of range: " + strconv.Itoa(windowLog)))
	}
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
	p := Parameters{int(e.w), int(e.c), int(e.h), int(e.s), int(e.m), int(e.t), e.st, false}
	if level < 0 {
		p.TargetLength, p.StoreLiterals = -level, true
	}
	if size >= 0 && size < 1<<p.WindowLog {
		p.WindowLog = max(MinWindowLog, bits.Len64(uint64(max(size-1, 0))))
	}
	if windowLog != 0 {
		p.WindowLog = windowLog
	}
	p.HashLog = min(p.HashLog, p.WindowLog+1)
	if p.Strategy >= BinaryTreeLazy2 {
		p.ChainLog = min(p.ChainLog, p.WindowLog+1)
	} else {
		p.ChainLog = min(p.ChainLog, p.WindowLog)
	}
	return p, nil
}
