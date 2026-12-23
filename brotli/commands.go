package brotli

import "recursiveai.org/go/onearchive/internal/brotlibits"

// commands decodes the commands of a compressed meta-block (RFC 7932 9.3 and
// 10).
func (d *decoder) commands() status {
	for {
		switch d.stage {
		case stageCommand:
			if d.mlen == 0 {
				if d.last && !d.Align() {
					return d.fail("zero bits to the end of the last byte")
				}
				d.endMetaBlock()
				return statusNext
			}
			if d.NB <= 56 && d.IP <= len(d.In)-8 {
				d.fast()
				if d.stage != stageCommand || d.mlen == 0 {
					continue
				}
			}
			if d.left[commandCategory] == 0 {
				if s := d.switchBlock(commandCategory); s != statusNext {
					return s
				}
			}
			m := d.Mark()
			sym := d.Symbol(d.arena[d.codes[commandCategory][d.btype[commandCategory]]:])
			info := &commandTable[sym&1023]
			insert := int(info.insertBase) + int(d.Read(uint(info.insertExtra)))
			length := int(info.copyBase) + int(d.Read(uint(info.copyExtra)))
			if d.Short {
				d.Restore(m)
				return statusInput
			}
			d.left[commandCategory]--
			if insert > d.mlen {
				return d.fail("literals within the meta-block length")
			}
			d.insert, d.copyLen, d.implicit = insert, length, info.implicit
			d.stage = stageLiterals
			fallthrough
		case stageLiterals:
			if d.insert > 0 {
				if s := d.literals(); s != statusNext {
					return s
				}
			}
			if d.mlen == 0 {
				// The copy of the last command is not used.
				d.stage = stageCommand
				continue
			}
			d.stage = stageDistance
			fallthrough
		case stageDistance:
			if s := d.distance(); s != statusNext {
				return s
			}
		case stageCopy:
			n := min(d.copyLen, len(d.out)-d.op)
			if n > 0 {
				out := d.out[d.op : d.op+n]
				from, i := d.op-d.dist, 0
				if from < 0 { // it starts at the end of a Reader's window
					i = copy(out, d.out[from+len(d.out):])
					from = -i
				}
				// An overlapping copy repeats what it has just written.
				for i < n {
					i += copy(out[i:], d.out[max(from, 0):d.op+i])
				}
				d.op += n
				d.copyLen -= n
				d.mlen -= n
			}
			if d.copyLen > 0 {
				return statusFull
			}
			d.stage = stageCommand
		case stageWord:
			n := copy(d.out[d.op:], d.word)
			d.word = d.word[n:]
			d.op += n
			d.mlen -= n
			if len(d.word) > 0 {
				return statusFull
			}
			d.stage = stageCommand
		}
	}
}

// literals decodes the d.insert literals of a command.
func (d *decoder) literals() status {
	for d.insert > 0 {
		if d.left[literalCategory] == 0 {
			if s := d.switchBlock(literalCategory); s != statusNext {
				return s
			}
		}
		n := min(d.insert, d.left[literalCategory], len(d.out)-d.op)
		if n <= 0 {
			return statusFull
		}
		out := d.out[d.op : d.op+n]
		t := d.btype[literalCategory]
		done := n
		if d.trees[literalCategory] == 1 {
			table := d.arena[d.codes[literalCategory][0]:]
			for i := range out {
				c := d.Symbol(table)
				if d.Short {
					done = i
					break
				}
				out[i] = byte(c)
			}
		} else {
			lut := &contextLookup[d.modes[t]&3]
			cmap := (*[64]uint8)(d.litMap[64*t:])
			p1, p2 := d.previous(d.op)
			for i := range out {
				tree := cmap[(lut[p1]|lut[256+int(p2)])&63]
				c := byte(d.Symbol(d.arena[d.codes[literalCategory][tree]:]))
				if d.Short {
					done = i
					break
				}
				out[i] = c
				p2, p1 = p1, c
			}
		}
		d.op += done
		d.insert -= done
		d.mlen -= done
		d.left[literalCategory] -= done
		if d.Short {
			d.Short = false // a symbol that is short takes nothing
			return statusInput
		}
	}
	return statusNext
}

// distance reads the distance of a command (RFC 7932 4) and sets up the copy
// or the dictionary word it asks for.
func (d *decoder) distance() status {
	dist, push := d.ring[0], false
	if !d.implicit {
		if d.left[distanceCategory] == 0 {
			if s := d.switchBlock(distanceCategory); s != statusNext {
				return s
			}
		}
		m := d.Mark()
		tree := d.distMap[4*d.btype[distanceCategory]+max(min(d.copyLen-2, 3), 0)]
		code := d.Symbol(d.arena[d.codes[distanceCategory][tree]:])
		push = code != 0
		switch {
		case code < 4:
			dist = d.ring[code&3]
		case code < 16:
			dist = d.shortDistance(code)
		case code < 16+d.ndirect:
			dist = code - 15
		default:
			x := code - d.ndirect - 16
			n := uint(1 + x>>(d.npostfix+1))
			offset := (2+(x>>d.npostfix)&1)<<n - 4
			extra := int(d.Read(n))
			dist = (offset+extra)<<d.npostfix + x&(1<<d.npostfix-1) + d.ndirect + 1
		}
		if d.Short {
			d.Restore(m)
			return statusInput
		}
		d.left[distanceCategory]--
		if dist <= 0 {
			return d.fail("a positive distance")
		}
	}
	longest := min(d.window, d.op-d.base)
	if dist <= longest {
		if d.copyLen > d.mlen {
			return d.fail("a copy within the meta-block length")
		}
		if push {
			d.ring = [4]int{dist, d.ring[0], d.ring[1], d.ring[2]}
		}
		d.dist, d.stage = dist, stageCopy
		return statusNext
	}
	// A distance beyond the window names a dictionary word (RFC 7932 8).
	n := d.copyLen
	if n < brotlibits.MinWordLength || n > brotlibits.MaxWordLength {
		return d.fail("a distance within the window, or a word of 4 to 24 bytes")
	}
	if !d.dictionaryWord(dist-longest-1, n) {
		return d.fail("a word and transform of the dictionary")
	}
	if len(d.word) > d.mlen {
		return d.fail("a word within the meta-block length")
	}
	d.stage = stageWord
	return statusNext
}

// shortDistance is the distance of codes 4 to 15: 4 to 9 offset the last
// distance, 10 to 15 the one before.
func (d *decoder) shortDistance(code int) int {
	i, k := 0, code-4
	if k >= 6 {
		i, k = 1, k-6
	}
	delta := 1 + k>>1
	if k&1 == 0 {
		delta = -delta
	}
	return d.ring[i] + delta
}

// dictionaryWord sets d.word to the transformed word id of n bytes, and
// reports whether the dictionary has it.
func (d *decoder) dictionaryWord(id, n int) bool {
	if n < brotlibits.MinWordLength || n > brotlibits.MaxWordLength {
		return false
	}
	transformID := id >> brotlibits.WordBits[n]
	if transformID >= brotlibits.NumTransforms {
		return false
	}
	at := brotlibits.WordOffset[n] + id&(1<<brotlibits.WordBits[n]-1)*n
	d.word = brotlibits.AppendTransform(d.wordBuf[:0], brotlibits.Dictionary[at:at+n], transformID)
	return true
}
