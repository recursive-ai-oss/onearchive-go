package zstd

import (
	"context"
	"encoding/binary"
	"math/bits"

	"recursiveai.org/go/onearchive/internal/xxhash"
)

// entropyStats counts what compressing samples with some content emits.
type entropyStats struct {
	lit       [256]uint32
	ll        [maxLLCode + 1]uint32
	ml        [maxMLCode + 1]uint32
	of        [maxOFCode + 1]uint32
	sequences bool
}

// measure parses each sample, with content as its history, and counts the
// literals and the codes of the sequences.
func (st *entropyStats) measure(ctx context.Context, content []byte, samples [][]byte) error {
	d := &Dictionary{data: content, content: content}
	e := encoders.Get().(*encoder)
	defer putEncoder(e)
	var window []byte
	for _, s := range samples {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(s) == 0 {
			continue
		}
		s = s[:min(len(s), 8<<20)]
		window = append(append(window[:0], content...), s...)
		cfg := writerConfig{contentSize: -1, sizeHint: -1, overlap: -1, dict: d}
		e.begin(cfg, DefaultLevel, int64(len(s)), 0)
		e.prime(window[:len(content)])
		rep := e.blocks.rep
		for pos := len(content); pos < len(window); pos += e.block {
			end := min(pos+e.block, len(window))
			store := &e.blocks.store
			store.reset()
			e.match.find(window[:end], pos, rep, nil, store)
			for _, c := range store.lits {
				st.lit[c]++
			}
			for _, q := range store.seqs {
				st.ll[llCode(q.lit)]++
				st.ml[mlCode(q.match-3)]++
				st.of[highBit(rep.code(q.off, q.lit))]++
				st.sequences = true
			}
		}
	}
	return nil
}

// textPrior stands for the literal counts when there are none to describe.
func textPrior() (n [256]uint32) {
	for c := range n {
		switch {
		case c == ' ':
			n[c] = 64
		case c >= 'a' && c <= 'z':
			n[c] = 32
		case c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
			n[c] = 16
		case c > ' ' && c < 127:
			n[c] = 8
		case c < ' ' || c == 127:
			n[c] = 2
		default:
			n[c] = 1
		}
	}
	return n
}

// header returns a dictionary file up to its content, with id 0 (RFC 8878 5),
// for content of the given length. Every symbol gets a code, so that any block
// can use the tables.
func (st *entropyStats) header(content int) []byte {
	b := binary.LittleEndian.AppendUint32(nil, dictionaryMagic)
	b = binary.LittleEndian.AppendUint32(b, 0)

	var h hufEncoder
	var w hufWriter
	count := st.lit
	for i := range count {
		count[i] = max(count[i], 1)
	}
	h.build(&count)
	tree, ok := w.appendTree(nil, &h)
	if !ok || st.lit == [256]uint32{} {
		count = textPrior()
		h.build(&count)
		tree, _ = w.appendTree(nil, &h)
	}
	b = append(b, tree...)

	offsets := max(17, bits.Len(uint(content+3))-1)
	for _, a := range []struct {
		kind   int
		counts []uint32
		max    uint
	}{
		{alphaOF, st.of[:min(offsets, maxOFCode)+1], maxOFLog},
		{alphaML, st.ml[:], maxMLLog},
		{alphaLL, st.ll[:], maxLLLog},
	} {
		if !st.sequences {
			d := alphabets[a.kind]
			b = appendNorm(b, d.norm, d.log)
			continue
		}
		counts := make([]uint32, len(a.counts))
		var total uint32
		for i, c := range a.counts {
			counts[i] = max(c, 1)
			total += counts[i]
		}
		log := tableLog(int(total), len(counts), a.max)
		var norm [maxMLCode + 2]int16
		normalize(norm[:], counts, total, log)
		b = appendNorm(b, norm[:], log)
	}
	for _, r := range [3]uint32{1, 4, 8} {
		b = binary.LittleEndian.AppendUint32(b, r)
	}
	return b
}

// assemble puts header and content together under id, or one derived from the
// bytes if id is 0, and reads the result back.
func assemble(header, content []byte, id uint32) (*Dictionary, error) {
	b := append(header, content...)
	if id == 0 {
		const low, span = lastReservedBelow + 1, firstReservedAbove - lastReservedBelow - 1
		id = uint32(low + xxhash.Sum64(b, 0)%span)
	}
	binary.LittleEndian.PutUint32(b[4:], id)
	return ParseDictionary(b)
}
