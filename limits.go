package onearchive

// The values that a zero field of Limits stands for in this package. The format
// packages share the first five; their window and memory defaults follow their
// formats, and are documented there.
const (
	DefaultMaxEntries        = 100_000
	DefaultMaxTotalSize      = 1 << 30
	DefaultMaxExpansionRatio = 1000
	DefaultMaxNameLength     = 4096
	DefaultMaxNameDepth      = 64

	// DefaultMaxWindowSize is the largest Zstandard window, or xz, lzip or
	// LZMA dictionary, that a compressed archive or file may declare. It fits
	// xz and lzip up to level 6; raise MaxWindowSize for the larger ones.
	DefaultMaxWindowSize = 8 << 20
	// DefaultMaxMemory is the largest PPMd model a 7z or zip entry may ask for.
	DefaultMaxMemory = 256 << 20

	// ExpansionRatioGrace is the output below which MaxExpansionRatio is not
	// judged, so that small and very repetitive files are not refused.
	ExpansionRatioGrace = 32 << 20
)

// LargeArchiveLimits returns limits for large trusted-size archives, such as
// mail exports: 4,000,000 entries and 256 GiB of expanded content. Everything
// else keeps its default, so a bomb, a very deep path or a huge decoder window
// is still refused.
func LargeArchiveLimits() Limits {
	return Limits{MaxEntries: 4_000_000, MaxTotalSize: 256 << 30}
}
