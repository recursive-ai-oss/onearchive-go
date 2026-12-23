package zstdcore

import "encoding/binary"

// The default level and level 1 have search loops of their own, for the table
// sizes they have with content of any length. With the sizes constant, so are
// the shifts, the tables need no bounds checks and fewer values spill out of
// registers, which makes these levels a few per cent faster. The default level
// finds exactly what doubleFast would; level 1 skips sooner than fast does,
// which gives up a little size for speed.

const (
	dfLongLog  = 17
	dfShortLog = 16
	dfUp       = 64 - 8*5
)

const (
	found0 = iota
	foundRep
	foundLong
	foundShort
)

// probe searches from ip on until something can be matched there. It returns
// that position, the match position and what matched, having entered every
// position it looked at. It calls nothing, so that the loop stays tight.
func probe(win []byte, long *[1 << dfLongLog]uint32, short *[1 << dfShortLog]uint32,
	ip, anchor, r, limit int, maxDist, pm uint32) (int, int, int) {
	for ip < limit {
		v := binary.LittleEndian.Uint64(win[ip:])
		hl := v * hashPrime
		hs := v << dfUp * hashPrime
		il := hl >> (64 - dfLongLog)
		is := hs >> (64 - dfShortLog)
		tl, ts := uint32(hl>>(32-dfLongLog)), uint32(hs>>(32-dfShortLog))
		el, es := long[il], short[is]
		pos := uint32(ip+1) & pm
		long[il], short[is] = tl&^pm|pos, ts&^pm|pos
		if j := ip + 1 - r; j >= 0 && load32(win, j) == uint32(v>>8) {
			return ip, j, foundRep
		}
		if el^tl <= pm {
			if d := (uint32(ip+1) - el) & pm; d-1 < maxDist {
				if c := ip - int(d); c >= 0 && binary.LittleEndian.Uint64(win[c:]) == v {
					return ip, c, foundLong
				}
			}
		}
		if es^ts <= pm {
			if d := (uint32(ip+1) - es) & pm; d-1 < maxDist {
				if c := ip - int(d); c >= 0 && load32(win, c) == uint32(v) {
					return ip, c, foundShort
				}
			}
		}
		ip += 1 + (ip-anchor)>>8
	}
	return ip, 0, found0
}

// doubleFast3 is doubleFast with the tables of the default level.
func (m *MatchFinder) doubleFast3(win []byte, start int, rep Repeats, s *Block) int {
	long := (*[1 << dfLongLog]uint32)(m.hash)
	short := (*[1 << dfShortLog]uint32)(m.chain)
	maxDist, pm := uint32(m.maxDist), m.posMask
	end := len(win)
	limit := end - 8
	anchor := start
	for ip := start; ip < limit; {
		from, c, kind := probe(win, long, short, ip, anchor, m.repeat(rep[0]), limit, maxDist, pm)
		var at, off, n int
		switch kind {
		case found0:
			return anchor
		case foundRep:
			at, off = from+1, from+1-c
			n = 4 + matchLen(win, c+4, at+4, end)
		case foundLong:
			at, off = from, from-c
			n = 8 + matchLen(win, c+8, at+8, end)
		case foundShort:
			at = from
			n = 4 + matchLen(win, c+4, at+4, end)
			// A long match one byte further on is worth more.
			if at+1 < limit {
				v1 := binary.LittleEndian.Uint64(win[at+1:])
				h1 := v1 * hashPrime
				i1 := h1 >> (64 - dfLongLog)
				t1, e1 := uint32(h1>>(32-dfLongLog)), long[i1]
				long[i1] = t1&^pm | uint32(at+2)&pm
				if d1 := (uint32(at+2) - e1) & pm; e1^t1 <= pm && d1-1 < maxDist {
					if c1 := at + 1 - int(d1); c1 >= 0 && binary.LittleEndian.Uint64(win[c1:]) == v1 {
						if n1 := 8 + matchLen(win, c1+8, at+9, end); n1 > n {
							at, c, n = at+1, c1, n1
						}
					}
				}
			}
			off = at - c
		}
		if kind != foundRep {
			for at > anchor && c > 0 && win[at-1] == win[c-1] {
				at, c, n = at-1, c-1, n+1
			}
		}
		s.add(win[anchor:at], off, n)
		rep.Code(uint32(off), uint32(at-anchor))
		next := at + n
		ip = next
		if next < limit {
			// Two positions of the match are entered in both tables.
			i, j := from+2, next-2
			v, w := binary.LittleEndian.Uint64(win[i:]), binary.LittleEndian.Uint64(win[j:])
			vl, wl := v*hashPrime, w*hashPrime
			vs, ws := v<<dfUp*hashPrime, w<<dfUp*hashPrime
			pi, pj := uint32(i+1)&pm, uint32(j+1)&pm
			long[vl>>(64-dfLongLog)] = uint32(vl>>(32-dfLongLog))&^pm | pi
			short[vs>>(64-dfShortLog)] = uint32(vs>>(32-dfShortLog))&^pm | pi
			long[wl>>(64-dfLongLog)] = uint32(wl>>(32-dfLongLog))&^pm | pj
			short[ws>>(64-dfShortLog)] = uint32(ws>>(32-dfShortLog))&^pm | pj
			// Most matches are not followed by one at the second repeat
			// offset: look before calling.
			if k := next - int(rep[1]); k >= 0 && load32(win, k) == load32(win, next) {
				ip = m.immediate(win, next, &rep, s)
			}
		}
		anchor = ip
	}
	return anchor
}

const (
	fastLog = 14
	fastUp  = 64 - 8*6
)

// probe1 is probe for one table.
func probe1(win []byte, table *[1 << fastLog]uint32, ip, anchor, r, limit int, maxDist, pm uint32) (int, int, int) {
	for ip < limit {
		v := binary.LittleEndian.Uint64(win[ip:])
		h := v << fastUp * hashPrime
		i := h >> (64 - fastLog)
		tag := uint32(h >> (32 - fastLog))
		e := table[i]
		table[i] = tag&^pm | uint32(ip+1)&pm
		if j := ip + 1 - r; j >= 0 && load32(win, j) == uint32(v>>8) {
			return ip, j, foundRep
		}
		if e^tag <= pm {
			if d := (uint32(ip+1) - e) & pm; d-1 < maxDist {
				if c := ip - int(d); c >= 0 && load32(win, c) == uint32(v) {
					return ip, c, foundShort
				}
			}
		}
		// Bounded and varying with the content, as in fast.
		n := min((ip-anchor)>>4, 32)
		ip += 1 + n - int(tag>>8)&min(n, 7)
	}
	return ip, 0, found0
}

// fast1 is fast with the table of level 1, skipping sooner.
func (m *MatchFinder) fast1(win []byte, start int, rep Repeats, s *Block) int {
	table := (*[1 << fastLog]uint32)(m.hash)
	maxDist, pm := uint32(m.maxDist), m.posMask
	end := len(win)
	limit := end - 8
	anchor := start
	for ip := start; ip < limit; {
		from, c, kind := probe1(win, table, ip, anchor, m.repeat(rep[0]), limit, maxDist, pm)
		var at, off, n int
		switch kind {
		case found0:
			return anchor
		case foundRep:
			at, off = from+1, from+1-c
			n = 4 + matchLen(win, c+4, at+4, end)
		default:
			at, off = from, from-c
			n = 4 + matchLen(win, c+4, at+4, end)
			for at > anchor && c > 0 && win[at-1] == win[c-1] {
				at, c, n = at-1, c-1, n+1
			}
		}
		s.add(win[anchor:at], off, n)
		rep.Code(uint32(off), uint32(at-anchor))
		next := at + n
		if next < limit {
			v, w := binary.LittleEndian.Uint64(win[from+2:]), binary.LittleEndian.Uint64(win[next-2:])
			vh, wh := v<<fastUp*hashPrime, w<<fastUp*hashPrime
			table[vh>>(64-fastLog)] = uint32(vh>>(32-fastLog))&^pm | uint32(from+3)&pm
			table[wh>>(64-fastLog)] = uint32(wh>>(32-fastLog))&^pm | uint32(next-1)&pm
		}
		ip = next
		if k := next - int(rep[1]); next < limit && k >= 0 && load32(win, k) == load32(win, next) {
			ip = m.immediate(win, next, &rep, s)
		}
		anchor = ip
	}
	return anchor
}
