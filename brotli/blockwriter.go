package brotli

import (
	"recursiveai.org/go/onearchive/internal/brotlibits"
	"slices"
)

// writerParams says how much work goes into the entropy coding.
type writerParams struct {
	split      bool // several block types
	contexts   int  // context modes tried: 0 (no context modelling), 2 or 4
	guessMode  bool // cluster only the mode whose contexts alone cost least
	distParams bool // choose NPOSTFIX and NDIRECT
}

type distanceToken struct {
	dist  uint32 // used when short is negative
	extra uint32
	short int8
	ctx   uint8
	nbits uint8
	sym   uint16
}

// blockWriter writes compressed meta-blocks, and keeps its scratch space from
// one to the next.
type blockWriter struct {
	hb        brotlibits.Builder
	commands  []uint16 // insert-and-copy symbols
	literals  []uint16
	history   []uint16 // the two bytes before each literal, p1 | p2<<8
	distances []distanceToken
	symbols   []uint16
	states    [numCategories]blockState
	codes     [numCategories][]brotlibits.Code
}

// distanceChoices are the (NPOSTFIX, NDIRECT) pairs tried.
var distanceChoices = [...][2]uint32{{0, 0}, {0, 8}, {1, 0}, {1, 12}, {2, 0}, {2, 24}, {3, 0}}

// write appends the compressed meta-block of data[start:], whose commands are
// cmds. data[:start] is the history and base the stream position of data[0].
// ring is the decoder's, and is advanced.
func (bw *blockWriter) write(w *brotlibits.Writer, data []byte, start int, cmds []command, ring *distanceRing, base, window int64, p writerParams, mode Mode, last bool) {
	// The symbols of the commands, and their literals and distances.
	bw.commands, bw.literals, bw.history, bw.distances = bw.commands[:0], bw.literals[:0], bw.history[:0], bw.distances[:0]
	pos := start
	for _, c := range cmds {
		ic := insertCode(c.insert)
		for _, b := range data[pos : pos+int(c.insert)] {
			var p1, p2 byte
			if pos >= 2 {
				p1, p2 = data[pos-1], data[pos-2]
			} else if pos == 1 {
				p1 = data[0]
			}
			bw.literals = append(bw.literals, uint16(b))
			bw.history = append(bw.history, uint16(p1)|uint16(p2)<<8)
			pos++
		}
		if c.copy == 0 {
			bw.commands = append(bw.commands, uint16(commandSymbol(ic, 0, true)))
			continue
		}
		cc := copyCode(c.length)
		code := ring.shortCode(c.dist)
		sym := commandSymbol(ic, cc, code == 0)
		bw.commands = append(bw.commands, uint16(sym))
		if sym >= 128 {
			bw.distances = append(bw.distances, distanceToken{dist: c.dist, short: int8(code), ctx: uint8(min(c.length-2, 3))})
		}
		if code != 0 && int64(c.dist) <= min(window, base+int64(pos)) {
			ring.push(c.dist)
		}
		pos += int(c.copy)
	}

	npostfix, ndirect := uint(0), uint32(0)
	if mode == ModeFont {
		npostfix, ndirect = 1, 12
	} else if p.distParams {
		best := int64(-1)
		for _, c := range distanceChoices {
			var h [16 + 24 + 48<<3]uint32
			extra := int64(0)
			for i := range bw.distances {
				d := &bw.distances[i]
				s := int(d.short)
				if s < 0 {
					var n uint
					s, n, _ = distanceSymbol(d.dist, uint(c[0]), c[1])
					extra += int64(n)
				}
				h[s]++
			}
			if cost := histogramBits(h[:]) + extra*costOne; best < 0 || cost < best {
				best, npostfix, ndirect = cost, uint(c[0]), c[1]
			}
		}
	}
	for i := range bw.distances {
		d := &bw.distances[i]
		if d.short >= 0 {
			d.sym = uint16(d.short)
			continue
		}
		s, n, extra := distanceSymbol(d.dist, npostfix, ndirect)
		d.sym, d.nbits, d.extra = uint16(s), uint8(n), extra
	}
	distAlphabet := 16 + int(ndirect) + 48<<npostfix

	// Blocks.
	var splits [numCategories]blockSplit
	splits[literalCategory] = oneBlock(len(bw.literals))
	splits[commandCategory] = oneBlock(len(bw.commands))
	splits[distanceCategory] = oneBlock(len(bw.distances))
	if p.split {
		splits[literalCategory] = splitBlocks(bw.literals, 256, 512, 16)
		splits[commandCategory] = splitBlocks(bw.commands, brotlibits.MaxAlphabet, 256, 16)
		bw.symbols = bw.symbols[:0]
		for i := range bw.distances {
			bw.symbols = append(bw.symbols, bw.distances[i].sym)
		}
		splits[distanceCategory] = splitBlocks(bw.symbols, distAlphabet, 256, 16)
	}

	modes, litMap, litHists := bw.literalContexts(splits[literalCategory], p, mode)
	distMap, distHists := bw.distanceContexts(splits[distanceCategory], distAlphabet, p)
	cmdHists := make([][]uint32, splits[commandCategory].n)
	for i := range cmdHists {
		cmdHists[i] = make([]uint32, brotlibits.MaxAlphabet)
	}
	{
		i := 0
		for b, t := range splits[commandCategory].types {
			for range splits[commandCategory].lengths[b] {
				cmdHists[t][bw.commands[i]]++
				i++
			}
		}
	}

	// The header (RFC 7932 9.2).
	writeLengthHeader(w, len(data)-start, last)
	if !last {
		w.Put(1, 0) // compressed
	}
	for c := range bw.states {
		bw.states[c].writeHeader(w, &bw.hb, splits[c])
	}
	w.Put(2, uint32(npostfix))
	w.Put(4, ndirect>>npostfix)
	for _, m := range modes {
		w.Put(2, uint32(m))
	}
	writeContextMap(w, &bw.hb, litMap, len(litHists))
	writeContextMap(w, &bw.hb, distMap, len(distHists))
	for c, hists := range [numCategories][][]uint32{litHists, cmdHists, distHists} {
		bw.codes[c] = slices.Grow(bw.codes[c][:0], len(hists))[:len(hists)]
		for i, h := range hists {
			bw.hb.WriteCode(w, h, &bw.codes[c][i])
		}
	}

	// The commands.
	lit, dist := 0, 0
	states := &bw.states
	for i, c := range cmds {
		bt := states[commandCategory].next(w)
		sym := int(bw.commands[i])
		bw.codes[commandCategory][bt].Put(w, sym)
		ic := insertCode(c.insert)
		cc := 0
		if c.copy != 0 {
			cc = copyCode(c.length)
		}
		w.Put(uint(insertExtra[ic]), c.insert-insertBase[ic])
		if c.copy != 0 {
			w.Put(uint(copyExtra[cc]), c.length-copyBase[cc])
		} else {
			w.Put(uint(copyExtra[cc]), 0)
		}
		for range c.insert {
			t := states[literalCategory].next(w)
			h := bw.history[lit]
			lut := &contextLookup[0]
			if modes != nil {
				lut = &contextLookup[modes[t]&3]
			}
			tree := litMap[64*t+int((lut[h&0xff]|lut[256+int(h>>8)])&63)]
			bw.codes[literalCategory][tree].Put(w, int(bw.literals[lit]))
			lit++
		}
		if c.copy != 0 && sym >= 128 {
			t := states[distanceCategory].next(w)
			d := &bw.distances[dist]
			bw.codes[distanceCategory][distMap[4*t+int(d.ctx)]].Put(w, int(d.sym))
			w.Put(uint(d.nbits), d.extra)
			dist++
		}
	}
}

// literalContexts chooses a context mode for each literal block type and the
// prefix codes the contexts share.
func (bw *blockWriter) literalContexts(split blockSplit, p writerParams, mode Mode) (modes []uint8, cmap []uint8, hists [][]uint32) {
	modes = make([]uint8, split.n)
	cmap = make([]uint8, 64*split.n)
	if p.contexts == 0 {
		hists = make([][]uint32, split.n)
		for i := range hists {
			hists[i] = make([]uint32, 256)
		}
		i := 0
		for b, t := range split.types {
			for range split.lengths[b] {
				hists[t][bw.literals[i]]++
				i++
			}
		}
		for t := range split.n {
			for c := range 64 {
				cmap[64*t+c] = uint8(t)
			}
		}
		return modes, cmap, hists
	}
	candidates := []uint8{2, 3} // UTF8, Signed
	if p.contexts == 4 {
		candidates = []uint8{2, 3, 0, 1}
	}
	if mode == ModeText {
		candidates = candidates[:1]
	}
	limit := 8
	if p.contexts == 4 {
		limit = 16
	}
	store := make([]uint32, 64*256)
	var kept []uint32
	if p.guessMode {
		kept = make([]uint32, len(store))
	}
	byContext := make([][]uint32, 64)
	for c := range byContext {
		byContext[c] = store[256*c : 256*(c+1)]
	}
	var local [][]uint32          // the codes of all types, before they are shared
	of := make([]int, 64*split.n) // the local code of each context
	for t := range split.n {
		var bestOf []int
		var bestGroups [][]uint32
		best := int64(-1)
		for _, m := range candidates {
			clear(store)
			lut := &contextLookup[m]
			i := 0
			for b, bt := range split.types {
				n := split.lengths[b]
				if int(bt) == t {
					for j := i; j < i+n; j++ {
						h := bw.history[j]
						byContext[(lut[h&0xff]|lut[256+int(h>>8)])&63][bw.literals[j]]++
					}
				}
				i += n
			}
			if p.guessMode {
				cost := int64(0)
				for _, h := range byContext {
					cost += histogramBits(h)
				}
				if best < 0 || cost < best {
					best, modes[t] = cost, m
					copy(kept, store)
				}
				continue
			}
			of64, groups := cluster(byContext, limit)
			cost := int64(0)
			for _, g := range groups {
				cost += histogramBits(g)
			}
			if best < 0 || cost < best {
				best, bestOf, bestGroups, modes[t] = cost, of64, groups, m
			}
		}
		if p.guessMode {
			copy(store, kept)
			bestOf, bestGroups = cluster(byContext, limit)
		}
		for c, g := range bestOf {
			of[64*t+c] = len(local) + g
		}
		local = append(local, bestGroups...)
	}
	if split.n == 1 {
		// Clustering has already joined what gains by it.
		for i, g := range of {
			cmap[i] = uint8(g)
		}
		return modes, cmap, local
	}
	shared, hists := cluster(local, maxBlockTypes)
	for i, g := range of {
		cmap[i] = uint8(shared[g])
	}
	return modes, cmap, hists
}

func (bw *blockWriter) distanceContexts(split blockSplit, alphabet int, p writerParams) (cmap []uint8, hists [][]uint32) {
	by := make([][]uint32, 4*split.n)
	for i := range by {
		by[i] = make([]uint32, alphabet)
	}
	i := 0
	for b, t := range split.types {
		for range split.lengths[b] {
			ctx := 0
			if p.contexts > 0 {
				ctx = int(bw.distances[i].ctx)
			}
			by[4*int(t)+ctx][bw.distances[i].sym]++
			i++
		}
	}
	cmap = make([]uint8, 4*split.n)
	if p.contexts == 0 {
		hists = make([][]uint32, split.n)
		for t := range hists {
			hists[t] = by[4*t]
			for c := range 4 {
				cmap[4*t+c] = uint8(t)
			}
		}
		return cmap, hists
	}
	of, hists := cluster(by, maxBlockTypes)
	for i, g := range of {
		cmap[i] = uint8(g)
	}
	return cmap, hists
}
