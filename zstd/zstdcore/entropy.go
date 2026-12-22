package zstdcore

import "encoding/binary"

// Entropy is what a formatted dictionary gives the first block of a frame: its
// Huffman tree, its three FSE tables and its repeat offsets (RFC 8878 5). It is
// immutable and safe for concurrent use. Give it to BlockWriter.Reset and
// BlockDecoder.Reset.
type Entropy struct {
	parsed     bool
	huf        HuffmanTable
	ll, of, ml seqTable
	rep        Repeats

	// The same tables for the encoder.
	hufEnc HuffmanEncodingTable
	enc    [3]EncodingTable
}

// Repeats returns the repeat offsets of the dictionary.
func (e *Entropy) Repeats() Repeats { return e.rep }

// ParseEntropy reads the entropy tables of a dictionary: data is what follows
// the dictionary's id, and n is how much of it they take, the content being the
// rest. The repeat offsets must lie within that content.
func ParseEntropy(data []byte) (e *Entropy, n int, err error) {
	e = &Entropy{parsed: true}
	var scratch hufScratch
	at, err := e.huf.readTree(data, &scratch)
	if err != nil {
		return nil, 0, err
	}
	e.hufEnc.fromWeights(&scratch, e.huf.log)
	for _, a := range []struct {
		kind  *seqKind
		table *seqTable
		enc   *EncodingTable
	}{{&ofKind, &e.of, &e.enc[alphaOF]}, {&mlKind, &e.ml, &e.enc[alphaML]}, {&llKind, &e.ll, &e.enc[alphaLL]}} {
		var norm [maxMLCode + 1]int16
		log, _, used, err := readNorm(data[at:], norm[:a.kind.maxSymbol+1], a.kind.maxLog)
		if err != nil {
			return nil, 0, shift(err, at)
		}
		a.table.build(a.kind, norm[:a.kind.maxSymbol+1], log)
		a.enc.build(norm[:a.kind.maxSymbol+1], log)
		at += used
	}
	if len(data)-at < 12 {
		return nil, 0, truncated(len(data), "three repeat offsets")
	}
	n = at + 12
	for i := range e.rep {
		r := binary.LittleEndian.Uint32(data[at+4*i:])
		if r == 0 || uint64(r) > uint64(len(data)-n) {
			return nil, 0, corrupt(at+4*i, "a repeat offset within the dictionary content")
		}
		e.rep[i] = r
	}
	return e, n, nil
}
