package lzma

import "recursiveai.org/go/onearchive/lzma/lzmacore"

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
	HashChain3  = MatchFinder(lzmacore.HC3)
	HashChain4  = MatchFinder(lzmacore.HC4)
	BinaryTree2 = MatchFinder(lzmacore.BT2)
	BinaryTree3 = MatchFinder(lzmacore.BT3)
	BinaryTree4 = MatchFinder(lzmacore.BT4)
)

// WriterOption configures a writer or a compression function. The values it
// sets are checked by the function taking it.
type WriterOption func(*writerOptions)

// WithExtreme selects the slower variant of the preset, for slightly smaller
// output.
func WithExtreme() WriterOption {
	return func(o *writerOptions) { o.Extreme = true }
}

// WithDictionarySize sets how far back a match may reach, from 4096 bytes to
// 768 MiB; 0 leaves the preset's, 256 KiB to 64 MiB. A decoder needs as much
// memory.
func WithDictionarySize(n uint32) WriterOption {
	return func(o *writerOptions) { o.DictSize = n }
}

// WithProperties sets the literal context bits (0 to 8), literal position bits
// (0 to 4) and position bits (0 to 4). The default is 3, 0, 2. LZMA2 allows lc
// + lp of at most 4.
func WithProperties(lc, lp, pb int) WriterOption {
	return func(o *writerOptions) { o.Properties, o.LC, o.LP, o.PB = true, lc, lp, pb }
}

// WithMode sets the mode; the preset's is ModeFast up to 3 and ModeNormal from
// 4. 0 leaves the preset's; another value that is no mode is refused.
func WithMode(m Mode) WriterOption {
	return func(o *writerOptions) { o.Mode = m }
}

// WithMatchFinder sets the match finder; the preset's is HashChain4 up to 3 and
// BinaryTree4 from 4. 0 leaves the preset's.
func WithMatchFinder(m MatchFinder) WriterOption {
	return func(o *writerOptions) { o.Finder = lzmacore.MatchFinder(m) }
}

// WithNiceLength sets the length, 2 to 273, from which a match is taken without
// looking for better. It is at least the bytes the match finder hashes, so 3 for
// HashChain3 and BinaryTree3 and 4 for HashChain4 and BinaryTree4. 0 leaves the
// preset's.
func WithNiceLength(n int) WriterOption {
	return func(o *writerOptions) { o.Nice = n }
}

// WithDepth sets how many candidates the match finder examines at a position, 1
// or more; 0 leaves the preset's.
func WithDepth(n int) WriterOption {
	return func(o *writerOptions) { o.Depth = n }
}

// WithEndMarker ends an LZMA stream with a marker even when its size is known.
// A stream of unknown size always has one. LZMA2 has none.
func WithEndMarker() WriterOption {
	return func(o *writerOptions) { o.EndMarker = true }
}

// WithContentSize declares the length of the data of an LZMA stream. A .lzma header
// records it, and the stream then needs no end marker. Writing more, or closing
// after less, fails with ErrContentSize. A Writer declares no size by default;
// Compress declares that of its input. LZMA2 ignores it.
func WithContentSize(n int64) WriterOption {
	return func(o *writerOptions) { o.HasSize, o.Size = true, n }
}

// WithJobSize makes LZMA2 compression cut the data into pieces of n bytes, at
// least 4096, and compress them on up to GOMAXPROCS goroutines. The pieces do
// not refer to each other, so the output is larger; it depends on n but not on
// the number of goroutines. The dictionary is lowered to n if it is larger. By
// default the data is one piece. LZMA streams ignore it.
func WithJobSize(n int) WriterOption {
	return func(o *writerOptions) { o.JobSize = n }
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
	JobSize        int // as WithJobSize gave it; 0 if the data is one piece
}

func resolve(preset int, opts []WriterOption) (lzmacore.Config, writerOptions, error) {
	var o writerOptions
	for _, set := range opts {
		set(&o)
	}
	c, err := configFor(preset, &o)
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
	return Settings{DictionarySize: c.DictionarySize, LC: c.LC, LP: c.LP, PB: c.PB, Mode: mode,
		MatchFinder: MatchFinder(c.MatchFinder), NiceLength: c.NiceLength, Depth: c.Depth, EndMarker: o.EndMarker, JobSize: o.JobSize}, nil
}

// String returns the name of the value: "fast" or "normal",
// or "unknown" for a value that is none of the constants.
func (m Mode) String() string {
	names := [...]string{"fast", "normal"}
	if m >= 1 && int(m)-1 < len(names) {
		return names[m-1]
	}
	return "unknown"
}

// String returns the name of the value: "HC3", "HC4", "BT2", "BT3" or "BT4",
// or "unknown" for a value that is none of the constants.
func (f MatchFinder) String() string {
	names := [...]string{"HC3", "HC4", "BT2", "BT3", "BT4"}
	if f >= 1 && int(f)-1 < len(names) {
		return names[f-1]
	}
	return "unknown"
}
