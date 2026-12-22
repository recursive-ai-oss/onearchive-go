package bzip2core

import (
	"errors"
	"slices"
)

const passes = 6 // refinements of the code tables

// TableChooser picks the code tables of a block and the one each group of
// GroupSize symbols uses. It keeps its memory between blocks. The zero value is
// ready.
type TableChooser struct {
	groups []uint8
	tables int
	freq   [MaxTables][MaxSymbols]uint32
	length [MaxTables][MaxSymbols]uint8
	alpha  int
}

// Choose picks 2 to 6 tables for symbols, those of a block as they are coded,
// the end symbol last. alphabet is the number of symbols that exist, 3 to
// MaxSymbols, and every symbol must be below it; maxBits, from MinCodeLength to
// MaxCodeLength, bounds the code lengths. There must be at least one symbol and
// no more than MaxSelectors groups.
func (c *TableChooser) Choose(symbols []uint16, alphabet, maxBits int) error {
	if alphabet < 3 || alphabet > MaxSymbols || maxBits < MinCodeLength || maxBits > MaxCodeLength {
		return errors.New("bzip2core: an alphabet of 3 to 258 and codes of 9 to 20 bits")
	}
	if len(symbols) == 0 || len(symbols) > MaxSelectors*GroupSize {
		return errors.New("bzip2core: from 1 to 900100 symbols")
	}
	for _, s := range symbols {
		if int(s) >= alphabet {
			return errors.New("bzip2core: a symbol outside the alphabet")
		}
	}
	c.choose(symbols, alphabet, maxBits)
	return nil
}

// Len returns the number of tables chosen.
func (c *TableChooser) Len() int { return c.tables }

// Lengths returns the code lengths of table t, one per symbol of the alphabet,
// or nil if there is no such table. The slice is valid until the next Choose.
func (c *TableChooser) Lengths(t int) []uint8 {
	if t < 0 || t >= c.tables {
		return nil
	}
	return c.length[t][:c.alpha]
}

// Selectors returns the table of each group. The slice is valid until the next
// Choose.
func (c *TableChooser) Selectors() []uint8 { return c.groups }

// choose deals the groups to the tables in order, and then each pass gives
// every group the table that codes it shortest and rebuilds the tables from the
// groups they received.
func (c *TableChooser) choose(symbols []uint16, alphabet, maxBits int) {
	n := len(symbols)
	tables := 6
	switch {
	case n < 200:
		tables = 2
	case n < 600:
		tables = 3
	case n < 1200:
		tables = 4
	case n < 2400:
		tables = 5
	}
	groups := (n + GroupSize - 1) / GroupSize
	c.alpha = alphabet
	c.groups = slices.Grow(c.groups[:0], groups)[:groups]
	for g := range c.groups {
		c.groups[g] = uint8(g * tables / groups)
	}
	c.count(symbols, tables, alphabet)
	for t := range tables {
		codeLengths(c.length[t][:alphabet], c.freq[t][:alphabet], maxBits)
	}

	for range passes {
		// Ten bits for each table hold the cost of a group in all of them.
		var cost [MaxSymbols]uint64
		for t := range tables {
			for s, l := range c.length[t][:alphabet] {
				cost[s] += uint64(l) << (10 * t)
			}
		}
		var changed [MaxTables]bool
		any := false
		for g := range c.groups {
			group := symbols[g*GroupSize : min((g+1)*GroupSize, n)]
			var sum uint64
			for _, s := range group {
				sum += cost[s]
			}
			best, bits := 0, sum&1023
			for t := 1; t < tables; t++ {
				if v := sum >> (10 * t) & 1023; v < bits {
					best, bits = t, v
				}
			}
			if old := c.groups[g]; int(old) != best {
				changed[old], changed[best], any = true, true, true
				c.groups[g] = uint8(best)
			}
		}
		if !any {
			break
		}
		c.count(symbols, tables, alphabet)
		for t := range tables {
			if changed[t] {
				codeLengths(c.length[t][:alphabet], c.freq[t][:alphabet], maxBits)
			}
		}
	}

	// Drop the tables no group uses. The format wants two at least.
	var inUse [MaxTables]bool
	for _, t := range c.groups {
		inUse[t] = true
	}
	var number [MaxTables]uint8
	kept := 0
	for t := range tables {
		if inUse[t] {
			number[t] = uint8(kept)
			c.length[kept] = c.length[t]
			kept++
		}
	}
	for g, t := range c.groups {
		c.groups[g] = number[t]
	}
	if kept == 1 {
		c.length[1] = c.length[0]
		kept = 2
	}
	c.tables = kept
}

// count tallies the symbols of the groups of each table.
func (c *TableChooser) count(symbols []uint16, tables, alphabet int) {
	for t := range tables {
		clear(c.freq[t][:alphabet])
	}
	for _, t := range c.groups {
		group := symbols[:min(GroupSize, len(symbols))]
		symbols = symbols[len(group):]
		freq := &c.freq[t]
		for _, s := range group {
			freq[s]++
		}
	}
}
