package zstdcore

import (
	"errors"
	"io"
)

// SequenceCode is a sequence as a block codes it: the offset is still the
// offset value, which Repeats.Resolve turns into a distance.
type SequenceCode struct {
	Literals, Length, Value uint32
}

// SequenceDecoder reads the bitstream of a sequences section (RFC 8878
// 3.1.1.3.2) one sequence at a time, with tables the caller built. It is for
// looking inside a block; BlockDecoder is the fast way to decode one. The zero
// SequenceDecoder holds no sequences.
type SequenceDecoder struct {
	br                        backReader
	ll, of, ml                seqTable
	llState, ofState, mlState uint32
	left                      int
	err                       error
}

// Reset starts on stream, which holds count sequences coded with the three
// tables; the tables are copied and stream is not. It returns an error for a
// table whose symbols or accuracy its alphabet does not allow, a stream without
// its end marker or too short for the three states, or a negative count.
func (d *SequenceDecoder) Reset(literalsLengths, offsets, matchLengths *Table, stream []byte, count int) error {
	d.left, d.err, d.br = 0, nil, backReader{}
	if count < 0 {
		return errors.New("zstdcore: a negative number of sequences")
	}
	for _, a := range []struct {
		from *Table
		to   *seqTable
		kind *seqKind
	}{{literalsLengths, &d.ll, &llKind}, {offsets, &d.of, &ofKind}, {matchLengths, &d.ml, &mlKind}} {
		if a.from == nil || len(a.from.states) == 0 || a.from.log > a.kind.maxLog || a.from.maxSymbol > a.kind.maxSymbol {
			return corrupt(0, "a "+a.kind.name+" table")
		}
		a.to.log = a.from.log
		for i, s := range a.from.states {
			base, extra := a.kind.value(int(s.Symbol))
			a.to.t[i] = fseEntry(extra) | fseEntry(s.Bits)<<8 | fseEntry(s.Base)<<16 | fseEntry(base)<<32
		}
	}
	if !d.br.init(stream) {
		return corrupt(len(stream), "a bitstream of sequences")
	}
	d.llState = d.br.read(d.ll.log)
	d.ofState = d.br.read(d.of.log)
	d.mlState = d.br.read(d.ml.log)
	if d.br.n < 0 {
		return truncated(len(stream), "the initial states of the sequences")
	}
	d.left = count
	return nil
}

// Next returns the next sequence, io.EOF after the last, and an error matching
// ErrFormat, from then on, if the stream ends inside one.
func (d *SequenceDecoder) Next() (SequenceCode, error) {
	if d.err != nil {
		return SequenceCode{}, d.err
	}
	if d.left == 0 {
		return SequenceCode{}, io.EOF
	}
	le := d.ll.t[d.llState&(1<<maxLLLog-1)]
	oe := d.of.t[d.ofState&(1<<maxLLLog-1)]
	me := d.ml.t[d.mlState&(1<<maxLLLog-1)]
	value := uint32(oe>>32) + d.br.read(uint(oe)&0xFF)
	length := uint32(me>>32) + d.br.read(uint(me)&0xFF)
	literals := uint32(le>>32) + d.br.read(uint(le)&0xFF)
	if d.left--; d.left > 0 {
		d.llState = uint32(le>>16)&0xFFFF + d.br.read(uint(le>>8)&0xFF)
		d.mlState = uint32(me>>16)&0xFFFF + d.br.read(uint(me>>8)&0xFF)
		d.ofState = uint32(oe>>16)&0xFFFF + d.br.read(uint(oe>>8)&0xFF)
	}
	if d.br.n < 0 {
		d.left, d.err = 0, truncated(0, "the rest of the sequences")
		return SequenceCode{}, d.err
	}
	return SequenceCode{literals, length, value}, nil
}

// Finished reports whether every sequence has been read and they used the whole
// stream, as a block requires.
func (d *SequenceDecoder) Finished() bool { return d.err == nil && d.left == 0 && d.br.n == 0 }
