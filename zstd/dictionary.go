package zstd

import (
	"bytes"
	"encoding/binary"
	"sync"
)

const (
	dictionaryMagic = 0xEC30A437
	minRawContent   = 8 // RFC 8878 5
)

// Dictionary is data that frames may refer to as if it preceded them: either
// bare content, or a file in the Zstandard dictionary format (RFC 8878 5),
// which also carries an id, entropy tables and repeat offsets. A Dictionary is
// immutable and safe for concurrent use.
type Dictionary struct {
	id      uint32
	data    []byte // the dictionary as a file
	content []byte // the part matches refer to
	tables  *dictTables

	mu     sync.Mutex
	primed []*primed // the matcher tables over content, one per parameter set
}

// dictTables is what a formatted dictionary gives the first block of a frame.
type dictTables struct {
	huf        hufTable
	ll, of, ml seqTable
	rep        [3]uint32

	// The same tables for the encoder.
	hufEnc hufEncoder
	enc    [3]fseEncoder
}

// NewDictionary returns a dictionary of bare content, which needs at least 8
// bytes, under the given id. Frames compressed with it name the id unless it
// is 0, and a decoder given a dictionary of id 0 as its default uses it for
// frames naming any id. The content is copied.
func NewDictionary(content []byte, id uint32) (*Dictionary, error) {
	if len(content) < minRawContent {
		return nil, formatError(0, "at least 8 bytes of dictionary content")
	}
	c := bytes.Clone(content)
	return &Dictionary{id: id, data: c, content: c}, nil
}

// ParseDictionary reads a dictionary. Data starting with the dictionary magic
// number is in the Zstandard dictionary format, whose id must not be 0;
// anything else is bare content of id 0, as NewDictionary takes it. The data is
// copied.
func ParseDictionary(data []byte) (*Dictionary, error) {
	if len(data) < 4 || binary.LittleEndian.Uint32(data) != dictionaryMagic {
		return NewDictionary(data, 0)
	}
	if len(data) < 8 {
		return nil, truncated(int64(len(data)), "a dictionary id")
	}
	b := bytes.Clone(data)
	d := &Dictionary{id: binary.LittleEndian.Uint32(b[4:]), data: b, tables: new(dictTables)}
	if d.id == 0 {
		return nil, formatError(4, "a dictionary id other than 0")
	}
	t := d.tables
	at := 8
	var scratch hufScratch
	n, err := t.huf.readTree(b[at:], &scratch)
	if err != nil {
		return nil, shift(err, int64(at))
	}
	at += n
	t.hufEnc.fromWeights(&scratch, t.huf.log)
	for _, a := range []struct {
		kind  *seqKind
		table *seqTable
		enc   *fseEncoder
	}{{&ofKind, &t.of, &t.enc[alphaOF]}, {&mlKind, &t.ml, &t.enc[alphaML]}, {&llKind, &t.ll, &t.enc[alphaLL]}} {
		var norm [maxMLCode + 1]int16
		log, _, used, err := readNorm(b[at:], norm[:a.kind.maxSymbol+1], a.kind.maxLog)
		if err != nil {
			return nil, shift(err, int64(at))
		}
		a.table.build(a.kind, norm[:a.kind.maxSymbol+1], log)
		a.enc.build(norm[:a.kind.maxSymbol+1], log)
		at += used
	}
	if len(b)-at < 12 {
		return nil, truncated(int64(len(b)), "three repeat offsets")
	}
	d.content = b[at+12:]
	for i := range t.rep {
		r := binary.LittleEndian.Uint32(b[at+4*i:])
		if r == 0 || uint64(r) > uint64(len(d.content)) {
			return nil, formatError(int64(at+4*i), "a repeat offset within the dictionary content")
		}
		t.rep[i] = r
	}
	return d, nil
}

// ID returns the id frames name the dictionary by; 0 if it has none.
func (d *Dictionary) ID() uint32 { return d.id }

// Content returns the bytes matches refer to. The caller must not change them.
func (d *Dictionary) Content() []byte { return d.content }

// Bytes returns the dictionary as a file: what ParseDictionary read, or the
// content of a bare dictionary. The caller must not change it.
func (d *Dictionary) Bytes() []byte { return d.data }

// HasEntropyTables reports whether the dictionary is in the Zstandard
// dictionary format, with entropy tables and repeat offsets.
func (d *Dictionary) HasEntropyTables() bool { return d.tables != nil }

// dictionary returns the dictionary for a frame that names id (0: none).
func (c *readerConfig) dictionary(id uint32) (*Dictionary, error) {
	if id == 0 {
		return c.dict, nil
	}
	for _, d := range c.dicts {
		if d != nil && d.id == id {
			return d, nil
		}
	}
	if d := c.dict; d != nil && (d.id == id || d.id == 0) {
		return d, nil
	}
	return nil, &DictionaryError{Format: "zstd", ID: id}
}
