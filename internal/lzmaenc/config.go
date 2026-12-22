package lzmaenc

import "fmt"

// Options is what a caller may set; a zero field is the preset's.
type Options struct {
	Extreme    bool
	DictSize   uint32
	Properties bool // LC, LP and PB are set
	LC, LP, PB int
	Finder     MatchFinder
	Fast       *bool
	Nice       int
	Depth      int
	EndMarker  bool
	HasSize    bool
	Size       int64
	JobSize    int
}

// The limits of the encoder's dictionary. A binary tree keeps two links per
// byte of it.
const (
	MinDictSize = 1 << 12
	MaxDictSize = 768 << 20
)

// presets follow the table of the xz manual: dictionary, match finder and mode.
// The nice lengths and depths are the onearchive family's.
var presets = [10]struct {
	dict        uint32
	finder      MatchFinder
	fast        bool
	nice, depth int
}{
	{256 << 10, HC4, true, 6, 6},
	{1 << 20, HC4, true, 8, 6},
	{2 << 20, HC4, true, 24, 12},
	{4 << 20, HC4, true, 48, 24},
	{4 << 20, BT4, false, 16, 0},
	{8 << 20, BT4, false, 32, 0},
	{8 << 20, BT4, false, 64, 0},
	{16 << 20, BT4, false, 64, 0},
	{32 << 20, BT4, false, 64, 0},
	{64 << 20, BT4, false, 64, 0},
}

// Resolve turns a preset and options into a Config.
func Resolve(preset int, o *Options) (Config, error) {
	bad := func(what string, v any) (Config, error) {
		return Config{}, fmt.Errorf("lzma: %s %v out of range", what, v)
	}
	if preset < 0 || preset > 9 {
		return bad("preset", preset)
	}
	p := presets[preset]
	if o.Extreme {
		if p.fast {
			p.finder, p.fast, p.nice, p.depth = BT4, false, 64, 0
		} else {
			p.nice = maxLen
		}
	}
	c := Config{DictSize: p.dict, LC: 3, PB: 2, Finder: p.finder, Nice: p.nice, Depth: p.depth, Fast: p.fast}
	if o.DictSize != 0 {
		if o.DictSize < MinDictSize || o.DictSize > MaxDictSize {
			return bad("dictionary size", o.DictSize)
		}
		c.DictSize = o.DictSize
	}
	if o.Properties {
		if o.LC < 0 || o.LC > 8 || o.LP < 0 || o.LP > 4 || o.PB < 0 || o.PB > 4 {
			return bad("lc, lp, pb", [3]int{o.LC, o.LP, o.PB})
		}
		c.LC, c.LP, c.PB = o.LC, o.LP, o.PB
	}
	if o.Finder != 0 {
		if o.Finder > BT4 {
			return bad("match finder", o.Finder)
		}
		c.Finder = o.Finder
	}
	if o.Fast != nil {
		c.Fast = *o.Fast
	}
	if o.Nice != 0 {
		if o.Nice < 2 || o.Nice > maxLen {
			return bad("nice length", o.Nice)
		}
		c.Nice = o.Nice
	}
	c.Nice = max(c.Nice, c.Finder.MinNice())
	switch {
	case o.Depth < 0:
		return bad("depth", o.Depth)
	case o.Depth > 0:
		c.Depth = o.Depth
	case o.Extreme && c.Finder.tree():
		c.Depth = max(16+c.Nice/2, 512)
	case o.Extreme:
		c.Depth = max(4+c.Nice/4, 100)
	case c.Depth != 0:
	case c.Finder.tree():
		c.Depth = 16 + c.Nice/2
	default:
		c.Depth = 4 + c.Nice/4
	}
	// The fastest presets do not look past a match of 3 bytes.
	c.Lazy = c.Nice
	if preset < 2 && !o.Extreme {
		c.Lazy = 3
	}
	if o.HasSize && o.Size < 0 {
		return bad("size", o.Size)
	}
	if o.JobSize != 0 {
		if o.JobSize < MinDictSize {
			return bad("job size", o.JobSize)
		}
		// A job cannot refer to what is outside it.
		c.DictSize = uint32(min(int64(c.DictSize), int64(o.JobSize)))
	}
	return c, nil
}
