package lzmacore

// The dictionary sizes an Encoder takes. A binary tree keeps two links per byte
// of the dictionary.
const (
	MinDictionarySize = 1 << 12
	MaxDictionarySize = 768 << 20
)

// Config is how an Encoder works. The zero value of a field picks the default
// given with it; LC, LP and PB have none, and 3, 0 and 2 are the usual ones.
// Package lzma's ResolveSettings gives the values of its presets.
type Config struct {
	// DictionarySize is how far back a match may reach, MinDictionarySize to
	// MaxDictionarySize; 0 means 8 MiB.
	DictionarySize uint32
	LC             int         // literal context bits, 0 to 8
	LP             int         // literal position bits, 0 to 4
	PB             int         // position bits, 0 to 4
	MatchFinder    MatchFinder // 0 means BT4
	// NiceLength is the match length, 2 to 273, that is taken without looking
	// further; 0 means 64. It is at least the bytes the match finder hashes: 3
	// for HC3 and BT3, 4 for HC4 and BT4.
	NiceLength int
	// Depth is the number of candidates examined at a position; 0 means
	// 16 + NiceLength/2 for a tree and 4 + NiceLength/4 for a chain. With Fast,
	// HC4 and a Depth of 4 or less the encoder keeps the candidates of a bucket
	// side by side, which is quicker: it then finds no match of 2 bytes, and
	// remembers only the first positions of a long match.
	Depth int
	// Fast chooses one symbol at a time instead of the cheapest way through
	// the data ahead.
	Fast bool
	// LazyLength is the length from which the fast parser takes a match without
	// looking at the next position; 0 means NiceLength.
	LazyLength int
}

// resolve fills in the defaults and checks the ranges.
func (c *Config) resolve() error {
	bad := outOfRange
	if c.DictionarySize == 0 {
		c.DictionarySize = 8 << 20
	}
	if c.MatchFinder == 0 {
		c.MatchFinder = BT4
	}
	if c.NiceLength == 0 {
		c.NiceLength = 64
	}
	switch {
	case c.DictionarySize < MinDictionarySize || c.DictionarySize > MaxDictionarySize:
		return bad("dictionary size", c.DictionarySize)
	case c.LC < 0 || c.LC > 8 || c.LP < 0 || c.LP > 4 || c.PB < 0 || c.PB > 4:
		return bad("lc, lp, pb", [3]int{c.LC, c.LP, c.PB})
	case c.MatchFinder > BT4:
		return bad("match finder", uint8(c.MatchFinder))
	case c.NiceLength < c.MatchFinder.minNice() || c.NiceLength > MaxMatch:
		return bad("nice length", c.NiceLength)
	case c.Depth < 0:
		return bad("depth", c.Depth)
	case c.LazyLength < 0:
		return bad("lazy length", c.LazyLength)
	}
	switch {
	case c.Depth != 0:
	case c.MatchFinder.tree():
		c.Depth = 16 + c.NiceLength/2
	default:
		c.Depth = 4 + c.NiceLength/4
	}
	if c.LazyLength == 0 {
		c.LazyLength = c.NiceLength
	}
	return nil
}

// NewEncoder returns an Encoder that has had Reset(cfg).
func NewEncoder(cfg Config) (*Encoder, error) {
	e := new(Encoder)
	if err := e.Reset(cfg); err != nil {
		return nil, err
	}
	return e, nil
}
