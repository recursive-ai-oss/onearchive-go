package zstd

import (
	"context"
	"encoding/binary"
	"math/bits"

	"recursiveai.org/go/onearchive/internal/xxhash"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// entropyStats counts what compressing samples with some content emits.
type entropyStats struct {
	lit       [256]uint32
	ll        [36]uint32 // by symbol of each alphabet
	ml        [53]uint32
	of        [32]uint32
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
		rep := e.blocks.Repeats()
		for pos := len(content); pos < len(window); pos += e.block {
			end := min(pos+e.block, len(window))
			store := &e.store
			if err := e.match.Find(store, window[:end], pos, rep, nil); err != nil {
				return err
			}
			for _, c := range store.Literals() {
				st.lit[c]++
			}
			for _, q := range store.Sequences() {
				st.ll[zstdcore.LiteralsLengthSymbol(int(q.Literals))]++
				st.ml[zstdcore.MatchLengthSymbol(int(q.Length))]++
				st.of[bits.Len32(rep.Code(q.Distance, q.Literals))-1]++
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

	var h zstdcore.HuffmanEncodingTable
	count := st.lit
	for i := range count {
		count[i] = max(count[i], 1)
	}
	// Every count is at least 1, so there is a tree to build.
	_ = h.Build(count[:], 0)
	tree, err := h.AppendDescription(nil)
	if err != nil || st.lit == [256]uint32{} {
		count = textPrior()
		_ = h.Build(count[:], 0)
		tree, _ = h.AppendDescription(nil)
	}
	b = append(b, tree...)

	offsets := max(17, bits.Len(uint(content+3))-1)
	for _, a := range []struct {
		kind   zstdcore.Alphabet
		counts []uint32
	}{
		{zstdcore.OffsetAlphabet, st.of[:min(offsets, len(st.of)-1)+1]},
		{zstdcore.MatchLengthAlphabet, st.ml[:]},
		{zstdcore.LiteralsLengthAlphabet, st.ll[:]},
	} {
		norm, log := zstdcore.DefaultCounts(a.kind)
		if st.sequences {
			counts := make([]uint32, len(a.counts))
			var total uint32
			for i, c := range a.counts {
				counts[i] = max(c, 1)
				total += counts[i]
			}
			log = zstdcore.AccuracyFor(a.kind.MaxAccuracy(), int(total), len(counts)-1)
			norm = make([]int16, len(counts))
			// Every symbol occurs, and the table has room for them all.
			_ = zstdcore.Normalize(norm, counts, log)
		}
		b, _ = zstdcore.AppendDescription(b, norm, log)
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
