// Package lzmacore holds the parts LZMA and LZMA2 are made of, for programs
// that write their own variant of them: an encoder that chooses its own matches
// or cuts its own chunks, a container with its own framing, or a decoder that
// needs to see inside a stream. Package lzma is built on the same code; use it,
// not this package, to simply compress or decompress.
//
// The parts, in the order a compressor uses them:
//
//   - [HashChain] and [BinaryTree] find earlier repeats of the input.
//   - [Model] holds the probabilities, [State] follows the symbols and [Price]
//     estimates what a bit will cost.
//   - [RangeEncoder] writes bits with those probabilities.
//   - [Encoder] does all of this: it takes data, chooses the symbols and codes
//     them, as one stream or in LZMA2 chunks of the caller's sizes.
//
// And for reading: [RangeDecoder] reads bits back, and [Decoder] reads symbols
// and keeps the window.
//
// The formats are those of the LZMA specification (lzma-specification.txt).
//
// No type here is safe for concurrent use. Bad data is an error or a Status,
// never a panic, and so is a bad argument.
package lzmacore
