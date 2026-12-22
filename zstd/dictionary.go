package zstd

import (
	"bytes"
	"encoding/binary"
	"sync"

	"recursiveai.org/go/onearchive/zstd/zstdcore"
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
	data    []byte            // the dictionary as a file
	content []byte            // the part matches refer to
	tables  *zstdcore.Entropy // nil for bare content

	mu     sync.Mutex
	primed []*primed // the matcher tables over content, one per parameter set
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
	d := &Dictionary{id: binary.LittleEndian.Uint32(b[4:]), data: b}
	if d.id == 0 {
		return nil, formatError(4, "a dictionary id other than 0")
	}
	tables, n, err := zstdcore.ParseEntropy(b[8:])
	if err != nil {
		return nil, shift(err, 8)
	}
	d.tables, d.content = tables, b[8+n:]
	return d, nil
}

// entropy and decodingContent are what a decoder takes of d, which may be nil.
func (d *Dictionary) entropy() *zstdcore.Entropy {
	if d == nil {
		return nil
	}
	return d.tables
}

func (d *Dictionary) decodingContent() []byte {
	if d == nil {
		return nil
	}
	return d.content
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
