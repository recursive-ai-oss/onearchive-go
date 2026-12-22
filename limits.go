package onearchive

// The values that a zero field of Limits stands for in this package. The format
// packages share the first five; their window and memory defaults follow their
// formats, and are documented there. This package keeps those window defaults:
// 128 MiB for Zstandard and 64 MiB for xz, lzip and LZMA around an archive, so
// that everything Create writes can be read back.
const (
	DefaultMaxEntries        = 100_000
	DefaultMaxTotalSize      = 1 << 30
	DefaultMaxExpansionRatio = 1000
	DefaultMaxNameLength     = 4096
	DefaultMaxNameDepth      = 64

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
