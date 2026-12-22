// Package filter implements the reversible transforms that make data compress
// better: the branch converters, which turn the relative targets of call and
// jump instructions into absolute ones, and the Delta filter, which replaces
// each byte by its difference from an earlier one. The xz and 7z formats chain
// them before their compressor.
//
// A Converter works in place on a slice; NewReader and NewWriter put one over a
// stream. No transform changes the length of the data.
package filter
