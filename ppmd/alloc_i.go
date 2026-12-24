// The allocator of variant I, from SubAlloc.hpp of Dmitry Shkarin's PPMd
// var.I rev. 1 (public domain).

package ppmd

// A free block holds a stamp of all ones, the next block of its list and its
// size in units.
const (
	freeStamp = ^uint32(0)
	nodeNext  = 4
	nodeUnits = 8
)

type freeList struct{ count, next uint32 }

type allocI struct {
	m    block
	size uint32 // Params.Memory
	region

	text, unitsStart, loUnit, hiUnit uint32
	glueCount                        uint32
	free                             [numClasses]freeList
}

// attach gives the model cleared memory for size bytes.
func (p *allocI) attach(size uint32) {
	p.detach()
	p.m, p.size = p.acquire(size), size
	p.loUnit, p.hiUnit = 0, uint32(len(p.m))
}

// detach gives the model's memory back. The model cannot be used until attach.
func (p *allocI) detach() {
	p.giveBack(p.m, p.loUnit, p.hiUnit)
	p.m = nil
}

func (p *allocI) reset() {
	p.note(p.loUnit, p.hiUnit)
	p.free = [numClasses]freeList{}
	p.text = uint32(len(p.m)) - p.size
	p.hiUnit = uint32(len(p.m))
	p.unitsStart = p.hiUnit - p.size/8/unitSize*7*unitSize
	p.loUnit = p.unitsStart
	p.unitsLo = min(p.unitsLo, p.unitsStart)
	p.glueCount = 0
}

func (p *allocI) insert(class int, r, units uint32) {
	l := &p.free[class]
	p.m.put32(r+nodeNext, l.next)
	l.next = r
	p.m.put32(r, freeStamp)
	p.m.put32(r+nodeUnits, units)
	l.count++
}

func (p *allocI) remove(class int) uint32 {
	l := &p.free[class]
	r := l.next
	l.next = p.m.u32(r + nodeNext)
	l.count--
	return r
}

// split frees what is left of a block of class old cut down to class new.
func (p *allocI) split(r uint32, old, new int) {
	nu := int(unitsOf[old]) - int(unitsOf[new])
	r += unitBytes(new)
	i := int(classOf[nu-1])
	if int(unitsOf[i]) != nu {
		i--
		k := int(unitsOf[i])
		p.insert(i, r, uint32(k))
		r += uint32(k) * unitSize
		nu -= k
	}
	p.insert(int(classOf[nu-1]), r, uint32(nu))
}

// glue joins adjacent free blocks.
func (p *allocI) glue() {
	m := p.m
	if p.loUnit != p.hiUnit {
		m[p.loUnit] = 0 // a guard: not free
	}
	var head, tail uint32
	for i := range numClasses {
		for p.free[i].next != 0 {
			r := p.remove(i)
			nu := m.u32(r + nodeUnits)
			if nu == 0 {
				continue
			}
			for {
				r2 := uint64(r) + uint64(nu)*unitSize
				if r2+unitSize > uint64(len(m)) || m.u32(uint32(r2)) != freeStamp {
					break
				}
				n2 := m.u32(uint32(r2) + nodeUnits)
				if n2 == 0 {
					break
				}
				nu += n2
				m.put32(uint32(r2)+nodeUnits, 0)
			}
			m.put32(r+nodeUnits, nu)
			if tail == 0 {
				head = r
			} else {
				m.put32(tail+nodeNext, r)
			}
			m.put32(r+nodeNext, 0)
			tail = r
		}
	}

	for r := head; r != 0; {
		b := r
		r = m.u32(r + nodeNext)
		nu := int(m.u32(b + nodeUnits))
		if nu == 0 {
			continue
		}
		for ; nu > 128; nu, b = nu-128, b+128*unitSize {
			p.insert(numClasses-1, b, 128)
		}
		i := int(classOf[nu-1])
		if int(unitsOf[i]) != nu {
			i--
			k := nu - int(unitsOf[i])
			p.insert(k-1, b+uint32(nu-k)*unitSize, uint32(k))
		}
		p.insert(i, b, uint32(unitsOf[i]))
	}
	p.glueCount = 1 << 13
}

func (p *allocI) allocRare(class int) uint32 {
	if p.glueCount == 0 {
		p.glue()
		if p.free[class].next != 0 {
			return p.remove(class)
		}
	}
	i := class
	for {
		i++
		if i == numClasses {
			n := unitBytes(class)
			p.glueCount--
			if p.unitsStart-p.text > n {
				p.unitsStart -= n
				p.unitsLo = min(p.unitsLo, p.unitsStart)
				return p.unitsStart
			}
			return 0
		}
		if p.free[i].next != 0 {
			break
		}
	}
	r := p.remove(i)
	p.split(r, i, class)
	return r
}

// alloc returns a block of units units for states, or 0.
func (p *allocI) alloc(units int) uint32 {
	class := int(classOf[units-1])
	if p.free[class].next != 0 {
		return p.remove(class)
	}
	if n := unitBytes(class); p.hiUnit-p.loUnit >= n {
		r := p.loUnit
		p.loUnit += n
		return r
	}
	return p.allocRare(class)
}

func (p *allocI) allocContext() uint32 {
	if p.hiUnit != p.loUnit {
		p.hiUnit -= unitSize
		return p.hiUnit
	}
	if p.free[0].next != 0 {
		return p.remove(0)
	}
	return p.allocRare(0)
}

// expand grows a block of oldNU units by one unit.
func (p *allocI) expand(r uint32, oldNU int) uint32 {
	i0 := int(classOf[oldNU-1])
	if i0 == int(classOf[oldNU]) {
		return r
	}
	r2 := p.alloc(oldNU + 1)
	if r2 != 0 {
		p.m.move(r2, r, uint32(oldNU)*unitSize)
		p.insert(i0, r, uint32(oldNU))
	}
	return r2
}

func (p *allocI) shrink(r uint32, oldNU, newNU int) uint32 {
	i0, i1 := int(classOf[oldNU-1]), int(classOf[newNU-1])
	if i0 == i1 {
		return r
	}
	if p.free[i1].next != 0 {
		r2 := p.remove(i1)
		p.m.move(r2, r, uint32(newNU)*unitSize)
		p.insert(i0, r, uint32(unitsOf[i0]))
		return r2
	}
	p.split(r, i0, i1)
	return r
}

func (p *allocI) release(r uint32, units int) {
	i := int(classOf[units-1])
	p.insert(i, r, uint32(unitsOf[i]))
}

// releaseContext frees a context unit, giving it back to the text area if it
// borders on it.
func (p *allocI) releaseContext(r uint32) {
	if r != p.unitsStart {
		p.insert(0, r, 1)
		return
	}
	p.m.put32(r, freeStamp)
	p.unitsStart += unitSize
}

// moveUp moves a block near the text area into a free block of its size higher
// up, so that the text area can grow.
func (p *allocI) moveUp(r uint32, units int) uint32 {
	i := int(classOf[units-1])
	if r > p.unitsStart+16*1024 || r > p.free[i].next {
		return r
	}
	r2 := p.remove(i)
	p.m.move(r2, r, uint32(units)*unitSize)
	size := uint32(unitsOf[i])
	if r != p.unitsStart {
		p.insert(i, r, size)
	} else {
		p.unitsStart += size * unitSize
	}
	return r2
}

// expandText gives the free blocks that border on the text area to it.
func (p *allocI) expandText() {
	m := p.m
	var count [numClasses]uint32
	for int(p.unitsStart) < len(m) && m.u32(p.unitsStart) == freeStamp {
		nu := m.u32(p.unitsStart + nodeUnits)
		if nu == 0 || nu > 128 {
			break
		}
		m.put32(p.unitsStart, 0)
		p.unitsStart += nu * unitSize
		count[classOf[nu-1]]++
	}
	for i := range count {
		var prev uint32 // 0 for the list head
		for count[i] != 0 {
			next := p.free[i].next
			if prev != 0 {
				next = m.u32(prev + nodeNext)
			}
			if next == 0 {
				break
			}
			if m.u32(next) != 0 {
				prev = next
				continue
			}
			after := m.u32(next + nodeNext)
			if prev == 0 {
				p.free[i].next = after
			} else {
				m.put32(prev+nodeNext, after)
			}
			p.free[i].count--
			count[i]--
		}
	}
}

// used returns how many bytes of the memory hold something.
func (p *allocI) used() uint32 {
	v := p.size - (p.hiUnit - p.loUnit) - (p.unitsStart - p.text)
	for i := range p.free {
		v -= unitBytes(i) * p.free[i].count
	}
	return v
}
