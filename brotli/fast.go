package brotli

import (
	"encoding/binary"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// The fast path decodes whole commands with the bit reader and the output
// position in registers. It handles only what is certainly good: at anything
// else, an error or the end of the input or the output, it stops in front of
// the element and leaves it to the state machine of commands, which reports it.

// commandInfo is what an insert-and-copy symbol stands for (RFC 7932 5).
type commandInfo struct {
	insertBase, copyBase   uint16
	insertExtra, copyExtra uint8
	implicit               bool // the distance is the last one
}

// commandTable is longer than the alphabet so that a masked index needs no
// bounds check.
var commandTable = func() (t [1024]commandInfo) {
	for sym := range brotlibits.MaxAlphabet {
		cell := sym >> 6
		ic := int(cellInsert[cell]) + sym>>3&7
		cc := int(cellCopy[cell]) + sym&7
		t[sym] = commandInfo{uint16(insertBase[ic]), uint16(copyBase[cc]), insertExtra[ic], copyExtra[cc], sym < 128}
	}
	return
}()

type rootTable = [1 << brotlibits.RootBits]uint32

// literalTables are the tables of the current literal block type by context.
type literalTables struct {
	root [64]*rootTable
	off  [64]int32 // where each starts in the arena, for its second levels
}

// refill loads at least 56 bits. The caller has checked that ip <= len(in)-8
// and that nb < 64.
func refill(in []byte, ip int, val uint64, nb uint) (int, uint64, uint) {
	val |= binary.LittleEndian.Uint64(in[ip:]) << (nb & 63)
	return ip + int((63-nb)>>3), val, nb | 56
}

// secondLevel is the entry of a code longer than RootBits, e being the root
// entry and off the start of its table.
func secondLevel(arena []uint32, off int, e uint32, val uint64) uint32 {
	return arena[off+int(e>>16)+int(val>>brotlibits.RootBits)&(1<<((e-brotlibits.RootBits)&15)-1)]
}

// literalRun decodes literals of the only literal code, at off in the arena,
// until out is full or fewer than 8 bytes of input are left to load.
func literalRun(out, in []byte, arena []uint32, off, ip int, val uint64, nb uint) (int, int, uint64, uint) {
	root := (*rootTable)(arena[off:])
	ipMax := len(in) - 8
	i := 0
	// Three codes of at most 15 bits fit in one load.
	for ; i < len(out)-2 && ip <= ipMax; i += 3 {
		ip, val, nb = refill(in, ip, val, nb)
		e := root[uint8(val)]
		if uint8(e) > brotlibits.RootBits {
			e = secondLevel(arena, off, e, val)
		}
		val >>= e & 63
		nb -= uint(uint8(e))
		f := root[uint8(val)]
		if uint8(f) > brotlibits.RootBits {
			f = secondLevel(arena, off, f, val)
		}
		val >>= f & 63
		nb -= uint(uint8(f))
		g := root[uint8(val)]
		if uint8(g) > brotlibits.RootBits {
			g = secondLevel(arena, off, g, val)
		}
		val >>= g & 63
		nb -= uint(uint8(g))
		b := out[i : i+3]
		b[0], b[1], b[2] = byte(e>>16), byte(f>>16), byte(g>>16)
	}
	for ; i < len(out) && ip <= ipMax; i++ {
		ip, val, nb = refill(in, ip, val, nb)
		e := root[uint8(val)]
		if uint8(e) > brotlibits.RootBits {
			e = secondLevel(arena, off, e, val)
		}
		val >>= e & 63
		nb -= uint(uint8(e))
		out[i] = byte(e >> 16)
	}
	return i, ip, val, nb
}

// contextRun is literalRun where the code depends on the context of the two
// bytes before (RFC 7932 7.1).
func contextRun(out, in []byte, arena []uint32, t *literalTables, lut *[512]uint8, p1, p2 uint8, ip int, val uint64, nb uint) (int, int, uint64, uint) {
	ipMax := len(in) - 8
	i := 0
	for i < len(out) && ip <= ipMax {
		ip, val, nb = refill(in, ip, val, nb)
		for end := min(i+3, len(out)); i < end; i++ {
			c := (lut[p1] | lut[256+int(p2)]) & 63
			e := t.root[c][uint8(val)]
			if uint8(e) > brotlibits.RootBits {
				e = secondLevel(arena, int(t.off[c]), e, val)
			}
			val >>= e & 63
			nb -= uint(uint8(e))
			out[i] = byte(e >> 16)
			p2, p1 = p1, byte(e>>16)
		}
	}
	return i, ip, val, nb
}

// previous returns the two bytes before op, zero where there is no history. In
// a Reader's window the history continues at the end of the buffer.
func (d *decoder) previous(op int) (p1, p2 byte) {
	h := op - d.base
	if h > 0 {
		i := op - 1
		if i < 0 {
			i += len(d.out)
		}
		p1 = d.out[i]
	}
	if h > 1 {
		i := op - 2
		if i < 0 {
			i += len(d.out)
		}
		p2 = d.out[i]
	}
	return p1, p2
}

// useLiteralType builds the tables by context of literal block type t.
func (d *decoder) useLiteralType(t int) {
	cmap := (*[64]uint8)(d.litMap[64*t:])
	for i, tree := range cmap {
		off := d.codes[literalCategory][tree]
		d.lit.off[i] = off
		d.lit.root[i] = (*rootTable)(d.arena[off:])
	}
	d.litType = t
}

// fast decodes commands of the current meta-block for as long as it can. It
// starts at a command, with at least 8 bytes of input to load and at most 56
// bits held, and leaves d.stage at what is next.
func (d *decoder) fast() {
	in, out, arena := d.In, d.out, d.arena
	ipMax := len(in) - 8
	ip, val, nb := d.IP, d.Val, d.NB
	op, mlen := d.op, d.mlen
	stage := stageCommand
	var insert, length int
	var implicit bool
loop:
	for mlen > 0 && ip <= ipMax {
		if d.left[commandCategory] == 0 {
			d.IP, d.Val, d.NB = ip, val, nb
			s := d.switchBlock(commandCategory)
			ip, val, nb = d.IP, d.Val, d.NB
			if s != statusNext || ip > ipMax {
				break
			}
		}
		markIP, markVal, markNB := ip, val, nb
		ip, val, nb = refill(in, ip, val, nb)
		off := int(d.codes[commandCategory][uint8(d.btype[commandCategory])])
		e := (*rootTable)(arena[off:])[uint8(val)]
		if uint8(e) > brotlibits.RootBits {
			e = secondLevel(arena, off, e, val)
		}
		val >>= e & 63
		nb -= uint(uint8(e))
		info := &commandTable[(e>>16)&1023]
		n := uint(info.insertExtra)
		insert = int(info.insertBase) + int(val&(1<<(n&63)-1))
		val >>= n & 63
		nb -= n
		if ip > ipMax || insert > mlen {
			ip, val, nb = markIP, markVal, markNB
			break
		}
		ip, val, nb = refill(in, ip, val, nb)
		n = uint(info.copyExtra)
		length = int(info.copyBase) + int(val&(1<<(n&63)-1))
		val >>= n & 63
		nb -= n
		implicit = info.implicit
		d.left[commandCategory]--

		if insert > 0 {
			for insert > 0 {
				if d.left[literalCategory] == 0 {
					d.IP, d.Val, d.NB = ip, val, nb
					s := d.switchBlock(literalCategory)
					ip, val, nb = d.IP, d.Val, d.NB
					if s != statusNext {
						stage = stageLiterals
						break loop
					}
				}
				n := min(insert, d.left[literalCategory], len(out)-op)
				if n <= 0 || ip > ipMax {
					stage = stageLiterals
					break loop
				}
				var done int
				if d.trees[literalCategory] == 1 {
					done, ip, val, nb = literalRun(out[op:op+n], in, arena, int(d.codes[literalCategory][0]), ip, val, nb)
				} else {
					t := d.btype[literalCategory]
					if t != d.litType {
						d.useLiteralType(t)
					}
					p1, p2 := d.previous(op)
					done, ip, val, nb = contextRun(out[op:op+n], in, arena, &d.lit, &contextLookup[d.modes[uint8(t)]&3], p1, p2, ip, val, nb)
				}
				op += done
				insert -= done
				mlen -= done
				d.left[literalCategory] -= done
			}
			if mlen == 0 {
				break // the copy of the last command is not used
			}
		}

		dist, code := d.ring[0], 0
		if !implicit {
			if d.left[distanceCategory] == 0 {
				d.IP, d.Val, d.NB = ip, val, nb
				s := d.switchBlock(distanceCategory)
				ip, val, nb = d.IP, d.Val, d.NB
				if s != statusNext {
					stage = stageDistance
					break
				}
			}
		}
		markIP, markVal, markNB = ip, val, nb
		if !implicit {
			if ip > ipMax {
				stage = stageDistance
				break
			}
			ip, val, nb = refill(in, ip, val, nb)
			tree := d.distMap[(4*d.btype[distanceCategory]+min(length-2, 3))&(len(d.distMap)-1)]
			off := int(d.codes[distanceCategory][tree])
			e := (*rootTable)(arena[off:])[uint8(val)]
			if uint8(e) > brotlibits.RootBits {
				e = secondLevel(arena, off, e, val)
			}
			val >>= e & 63
			nb -= uint(uint8(e))
			code = int(e >> 16)
			if direct := code - 16 - d.ndirect; direct >= 0 {
				n := uint(1 + direct>>((d.npostfix+1)&63))
				high := (2+(direct>>(d.npostfix&63))&1)<<(n&63) - 4
				extra := int(val & (1<<(n&63) - 1))
				val >>= n & 63
				nb -= n
				dist = (high+extra)<<(d.npostfix&63) + direct&(1<<(d.npostfix&63)-1) + d.ndirect + 1
			} else if code >= 16 {
				dist = code - 15
			} else if code < 4 {
				dist = d.ring[code&3]
			} else if dist = d.shortDistance(code); dist <= 0 {
				ip, val, nb = markIP, markVal, markNB
				stage = stageDistance
				break
			}
		}

		longest := min(d.window, op-d.base)
		if dist <= longest {
			if length > mlen {
				ip, val, nb = markIP, markVal, markNB
				stage = stageDistance
				break
			}
			if !implicit {
				d.left[distanceCategory]--
				if code != 0 {
					d.ring[3], d.ring[2], d.ring[1], d.ring[0] = d.ring[2], d.ring[1], d.ring[0], dist
				}
			}
			from := op - dist
			if from < 0 {
				from += len(out)
			}
			end := op + length
			// 16 bytes at a time, writing past the end of the copy only
			// where the meta-block has more to put there.
			if dist >= 16 && length+16 <= mlen && end+16 <= len(out) && from+length+16 <= len(out) {
				*(*[16]byte)(out[op:]) = *(*[16]byte)(out[from:])
				for i := 16; i < length; i += 16 {
					*(*[16]byte)(out[op+i:]) = *(*[16]byte)(out[from+i:])
				}
			} else if end <= len(out) && from < op {
				// An overlapping copy repeats what it has just written.
				for i := op; i < end; {
					i += copy(out[i:end], out[from:i])
				}
			} else if end <= len(out) && from+length <= len(out) {
				copy(out[op:end], out[from:])
			} else {
				d.dist, stage = dist, stageCopy
				break
			}
			op = end
			mlen -= length
			continue
		}

		// A distance beyond the window names a dictionary word.
		if !d.dictionaryWord(dist-longest-1, length) || len(d.word) > mlen {
			ip, val, nb = markIP, markVal, markNB
			stage = stageDistance
			break
		}
		if !implicit {
			d.left[distanceCategory]--
		}
		if len(d.word) > len(out)-op {
			stage = stageWord
			break
		}
		w := copy(out[op:], d.word)
		op += w
		mlen -= w
	}
	d.IP, d.Val, d.NB = ip, val, nb
	d.op, d.mlen, d.stage = op, mlen, stage
	d.insert, d.copyLen, d.implicit = insert, length, implicit
}
