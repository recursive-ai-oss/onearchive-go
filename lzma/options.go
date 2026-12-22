package lzma

import "recursiveai.org/go/onearchive/internal/lzmaenc"

// DefaultPreset is the preset of the xz tool.
const DefaultPreset = 6

// Mode says how hard an encoder looks for the best symbols.
type Mode uint8

// The modes. ModeFast chooses one symbol at a time; ModeNormal plans the
// cheapest way through the data ahead, for smaller output.
const (
	ModeFast Mode = iota + 1
	ModeNormal
)

// MatchFinder is the structure an encoder finds earlier occurrences with.
type MatchFinder uint8

// The match finders, by the bytes they hash: hash chains are faster, binary
// trees find more.
const (
	HashChain3  = MatchFinder(lzmaenc.HC3)
	HashChain4  = MatchFinder(lzmaenc.HC4)
	BinaryTree2 = MatchFinder(lzmaenc.BT2)
	BinaryTree3 = MatchFinder(lzmaenc.BT3)
	BinaryTree4 = MatchFinder(lzmaenc.BT4)
)

// WriterOption configures a writer or a compression function. The values it
// sets are checked by the function taking it.
type WriterOption func(*lzmaenc.Options)

// WithExtreme selects the slower variant of the preset, for slightly smaller
// output.
func WithExtreme() WriterOption {
	return func(o *lzmaenc.Options) { o.Extreme = true }
}

// WithDictionarySize sets how far back a match may reach, from 4096 bytes to
// 768 MiB; 0 leaves the preset's, 256 KiB to 64 MiB. A decoder needs as much
// memory.
func WithDictionarySize(n uint32) WriterOption {
	return func(o *lzmaenc.Options) { o.DictSize = n }
}

// WithProperties sets the literal context bits (0 to 8), literal position bits
// (0 to 4) and position bits (0 to 4). The default is 3, 0, 2. LZMA2 allows lc
// + lp of at most 4.
func WithProperties(lc, lp, pb int) WriterOption {
	return func(o *lzmaenc.Options) { o.Properties, o.LC, o.LP, o.PB = true, lc, lp, pb }
}

// WithMode sets the mode; the preset's is ModeFast up to 3 and ModeNormal from
// 4. A value that is no mode leaves the preset's.
func WithMode(m Mode) WriterOption {
	return func(o *lzmaenc.Options) {
		if m == ModeFast || m == ModeNormal {
			fast := m == ModeFast
			o.Fast = &fast
		}
	}
}

// WithMatchFinder sets the match finder; the preset's is HashChain4 up to 3 and
// BinaryTree4 from 4. 0 leaves the preset's.
func WithMatchFinder(m MatchFinder) WriterOption {
	return func(o *lzmaenc.Options) { o.Finder = lzmaenc.MatchFinder(m) }
}

// WithNiceLength sets the length, 2 to 273, from which a match is taken without
// looking for better. A value below what the match finder hashes is raised to
// it. 0 leaves the preset's.
func WithNiceLength(n int) WriterOption {
	return func(o *lzmaenc.Options) { o.Nice = n }
}

// WithDepth sets how many candidates the match finder examines at a position; 0
// leaves the preset's.
func WithDepth(n int) WriterOption {
	return func(o *lzmaenc.Options) { o.Depth = n }
}

// WithEndMarker ends an LZMA stream with a marker even when its size is known.
// A stream of unknown size always has one. LZMA2 has none.
func WithEndMarker() WriterOption {
	return func(o *lzmaenc.Options) { o.EndMarker = true }
}

// WithSize declares the length of the data of an LZMA stream. A .lzma header
// records it, and the stream then needs no end marker. Writing more, or closing
// after less, fails with ErrSize. A Writer declares no size by default;
// Compress declares that of its input. LZMA2 ignores it.
func WithSize(n int64) WriterOption {
	return func(o *lzmaenc.Options) { o.HasSize, o.Size = true, n }
}

// WithJobSize makes LZMA2 compression cut the data into pieces of n bytes, at
// least 4096, and compress them on up to GOMAXPROCS goroutines. The pieces do
// not refer to each other, so the output is larger; it depends on n but not on
// the number of goroutines. The dictionary is lowered to n if it is larger. By
// default the data is one piece. LZMA streams ignore it.
func WithJobSize(n int) WriterOption {
	return func(o *lzmaenc.Options) { o.JobSize = n }
}

// Settings are what a preset and options amount to.
type Settings struct {
	DictionarySize uint32
	LC, LP, PB     int
	Mode           Mode
	MatchFinder    MatchFinder
	NiceLength     int
	Depth          int
	EndMarker      bool
}

func resolve(preset int, opts []WriterOption) (lzmaenc.Config, lzmaenc.Options, error) {
	var o lzmaenc.Options
	for _, set := range opts {
		set(&o)
	}
	c, err := lzmaenc.Resolve(preset, &o)
	return c, o, err
}

// ResolveSettings returns the settings that compression with this preset, 0 to
// 9, and these options would use, or the error it would fail with.
func ResolveSettings(preset int, opts ...WriterOption) (Settings, error) {
	c, o, err := resolve(preset, opts)
	if err != nil {
		return Settings{}, err
	}
	mode := ModeNormal
	if c.Fast {
		mode = ModeFast
	}
	return Settings{DictionarySize: c.DictSize, LC: c.LC, LP: c.LP, PB: c.PB, Mode: mode,
		MatchFinder: MatchFinder(c.Finder), NiceLength: c.Nice, Depth: c.Depth, EndMarker: o.EndMarker}, nil
}
