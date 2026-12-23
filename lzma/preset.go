package lzma

import (
	"fmt"
	"io/fs"

	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// writerOptions is what a caller may set; a zero field is the preset's.
type writerOptions struct {
	Extreme    bool
	DictSize   uint32
	Properties bool // LC, LP and PB are set
	LC, LP, PB int
	Finder     lzmacore.MatchFinder
	Mode       Mode
	Nice       int
	Depth      int
	EndMarker  bool
	HasSize    bool
	Size       int64
	JobSize    int
}

// presets follow the table of the xz manual: dictionary, match finder and mode.
// The nice lengths and depths are the onearchive family's, but for presets 0
// and 1: their chains are shallow enough for the encoder to keep in buckets,
// and lazy is the length from which their parser stops looking further.
var presets = [10]struct {
	dict        uint32
	finder      lzmacore.MatchFinder
	fast        bool
	nice, depth int
	lazy        int // 0 means nice
}{
	{256 << 10, lzmacore.HC4, true, 32, 4, 5},
	{1 << 20, lzmacore.HC4, true, 64, 4, 24},
	{2 << 20, lzmacore.HC4, true, 24, 12, 0},
	{4 << 20, lzmacore.HC4, true, 48, 24, 0},
	{4 << 20, lzmacore.BT4, false, 16, 0, 0},
	{8 << 20, lzmacore.BT4, false, 32, 0, 0},
	{8 << 20, lzmacore.BT4, false, 64, 0, 0},
	{16 << 20, lzmacore.BT4, false, 64, 0, 0},
	{32 << 20, lzmacore.BT4, false, 64, 0, 0},
	{64 << 20, lzmacore.BT4, false, 64, 0, 0},
}

// configFor turns a preset and options into an encoder's Config.
func configFor(preset int, o *writerOptions) (lzmacore.Config, error) {
	bad := func(what string, v any) (lzmacore.Config, error) {
		return lzmacore.Config{}, fmt.Errorf("lzma: %s %v out of range: %w", what, v, fs.ErrInvalid)
	}
	if preset < 0 || preset > 9 {
		return bad("preset", preset)
	}
	p := presets[preset]
	if o.Extreme {
		if p.fast {
			p.finder, p.fast, p.nice, p.depth, p.lazy = lzmacore.BT4, false, 64, 0, 0
		} else {
			p.nice = lzmacore.MaxMatch
		}
	}
	c := lzmacore.Config{DictionarySize: p.dict, LC: 3, PB: 2, MatchFinder: p.finder, NiceLength: p.nice, Depth: p.depth, Fast: p.fast}
	if o.DictSize != 0 {
		if o.DictSize < lzmacore.MinDictionarySize || o.DictSize > lzmacore.MaxDictionarySize {
			return bad("dictionary size", o.DictSize)
		}
		c.DictionarySize = o.DictSize
	}
	if o.Properties {
		if o.LC < 0 || o.LC > 8 || o.LP < 0 || o.LP > 4 || o.PB < 0 || o.PB > 4 {
			return bad("lc, lp, pb", [3]int{o.LC, o.LP, o.PB})
		}
		c.LC, c.LP, c.PB = o.LC, o.LP, o.PB
	}
	if o.Finder != 0 {
		if o.Finder > lzmacore.BT4 {
			return bad("match finder", uint8(o.Finder))
		}
		c.MatchFinder = o.Finder
	}
	switch o.Mode {
	case 0:
	case ModeFast, ModeNormal:
		c.Fast = o.Mode == ModeFast
	default:
		return bad("mode", uint8(o.Mode))
	}
	// The presets' own nice lengths are long enough for every match finder.
	if o.Nice != 0 {
		if o.Nice < minNice(c.MatchFinder) || o.Nice > lzmacore.MaxMatch {
			return bad("nice length", o.Nice)
		}
		c.NiceLength = o.Nice
	}
	switch {
	case o.Depth < 0:
		return bad("depth", o.Depth)
	case o.Depth > 0:
		c.Depth = o.Depth
	case o.Extreme && isTree(c.MatchFinder):
		c.Depth = max(16+c.NiceLength/2, 512)
	case o.Extreme:
		c.Depth = max(4+c.NiceLength/4, 100)
	case c.Depth != 0:
	case isTree(c.MatchFinder):
		c.Depth = 16 + c.NiceLength/2
	default:
		c.Depth = 4 + c.NiceLength/4
	}
	c.LazyLength = c.NiceLength
	if p.lazy != 0 {
		c.LazyLength = p.lazy
	}
	if o.HasSize && o.Size < 0 {
		return bad("size", o.Size)
	}
	if o.JobSize != 0 {
		if o.JobSize < lzmacore.MinDictionarySize {
			return bad("job size", o.JobSize)
		}
		// A job cannot refer to what is outside it.
		c.DictionarySize = uint32(min(int64(c.DictionarySize), int64(o.JobSize)))
	}
	return c, nil
}

func isTree(m lzmacore.MatchFinder) bool { return m >= lzmacore.BT2 }

// minNice is the bytes the match finder hashes.
func minNice(m lzmacore.MatchFinder) int {
	switch m {
	case lzmacore.HC3, lzmacore.BT3:
		return 3
	case lzmacore.BT2:
		return 2
	}
	return 4
}
