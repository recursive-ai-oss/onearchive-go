package zstd

import "recursiveai.org/go/onearchive/zstd/zstdcore"

// Compression levels, numbered as the zstd tool numbers them. A negative level
// -n trades size for speed as --fast=n does.
const (
	DefaultLevel = zstdcore.DefaultLevel
	MinLevel     = -maxBlockSize
	MaxLevel     = zstdcore.MaxLevel
)
