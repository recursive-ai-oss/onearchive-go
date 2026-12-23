package lz4

import (
	"errors"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/internal/cover"
)

// Dictionary is data that a compressor and a decompressor both treat as having
// come before the input, which helps small inputs. It is safe for concurrent
// use and prepares its compression tables once, so make one and reuse it.
type Dictionary struct {
	data []byte
	id   uint32

	once  [2]sync.Once
	table [2]*compressor
}

// NewDictionary makes a dictionary of content, of which only the last 64 KiB
// count, as matches reach no further. It copies content. The id is written in
// the headers of frames compressed with the dictionary and selects it when
// reading; 0 means no id: nothing is written, and such a dictionary is accepted
// for a frame naming any id.
func NewDictionary(content []byte, id uint32) *Dictionary {
	content = content[max(0, len(content)-windowSize):]
	return &Dictionary{data: append([]byte{}, content...), id: id}
}

// ID returns the dictionary's id; 0 means none.
func (d *Dictionary) ID() uint32 { return d.id }

// Bytes returns the content that is used. The caller must not modify it.
func (d *Dictionary) Bytes() []byte { return d.data }

// index returns a compressor whose tables hold the dictionary.
func (d *Dictionary) index(fast bool) *compressor {
	k, level := 1, 9
	if fast {
		k, level = 0, 1
	}
	d.once[k].Do(func() {
		c := getCompressor(level)
		// A new compressor or a cleared one starts at the base that
		// loadDictionary restores.
		c.clear()
		c.base, c.next = windowSize, windowSize
		c.index(d.data)
		d.table[k] = c
	})
	return d.table[k]
}

// Train builds a dictionary of at most maxSize bytes from samples
// that resemble the data to be compressed, such as earlier messages, by
// keeping the segments most samples share. maxSize 0 means 64 KiB, the most a
// block can refer back to. The result depends only on the arguments. It fails
// for a maxSize that is negative or above 64 KiB, and if the samples hold fewer
// than 8 bytes. id is as for NewDictionary.
func Train(samples [][]byte, maxSize int, id uint32) (*Dictionary, error) {
	if maxSize < 0 || maxSize > windowSize {
		return nil, core.Invalid(errors.New("lz4: a dictionary's size must be 0 to 64 KiB"))
	}
	if maxSize == 0 {
		maxSize = windowSize
	}
	content := cover.Select(samples, maxSize)
	if content == nil {
		return nil, errors.New("lz4: too little sample data to train a dictionary")
	}
	return NewDictionary(content, id), nil
}
