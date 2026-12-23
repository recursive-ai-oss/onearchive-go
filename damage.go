package onearchive

import (
	"slices"

	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/zip"
)

// DamageKind classifies a Damage record.
type DamageKind uint8

// The kinds of damage.
const (
	// DamageHeader: a header field of the file is wrong.
	DamageHeader DamageKind = iota + 1
	// DamageTruncated: the input ends early.
	DamageTruncated
	// DamageDirectory: the directory of a zip or compound file could not be
	// used, and entries were searched for. Entries that were lost altogether
	// cannot be named.
	DamageDirectory
	// DamageTable: part of a compound file's allocation tables or mini stream
	// is unusable.
	DamageTable
	// DamageEntry: an entry is wrong: it was repaired or ignored, or its
	// content is cut short, does not decode or fails its checksum.
	DamageEntry
	// DamageLink: the tree of a compound file was repaired: a link was dropped
	// or an entry that no storage led to was attached to the root.
	DamageLink
	// DamageSkippedBytes: bytes that belong to no entry were passed over.
	DamageSkippedBytes
	// DamageSearchCut: the search for entries stopped at its limit, so entries
	// may be missing.
	DamageSearchCut
)

// String returns a short description of the kind.
func (k DamageKind) String() string {
	names := [...]string{"header", "truncated", "directory", "allocation table",
		"entry", "link", "skipped bytes", "search cut short"}
	if k >= 1 && int(k) <= len(names) {
		return names[k-1]
	}
	return "unknown"
}

// Damage is one thing recovery found wrong.
type Damage struct {
	Kind   DamageKind
	Offset int64  // where in the file
	Length int64  // bytes affected; may be zero
	Name   string // the Name of the entry concerned; empty if none
	Err    error  // what was wrong; may be nil
}

// damageReporter is an entryReader of a format that recovers.
type damageReporter interface{ damage() []Damage }

// Damage lists what recovery has found wrong, in the order it was found. It is
// empty for a sound archive and without WithRecovery. A file that is missing
// altogether, as from a zip cut between two entries, shows only as the
// DamageDirectory or DamageTruncated record: check the list, not only the
// entries.
//
// Only compound files and zips are recovered:
//
//	format             damage is found               Entry.Damaged is set
//	compound file      at opening                    for files readable in part
//	zip                at opening, and as entries    for entries damaged at opening
//	                   are read
//	zip from a stream  as entries are reached        no
//	all others         never; they are not           no
//	                   recovered
//
// Extraction also sets Damaged on an entry it finds damaged while reading it.
// Records found while reading are those of the latest reading of the archive:
// ask after iterating or extracting, or use ExtractResult.Damage.
func (a *Archive) Damage() []Damage {
	if a.report == nil {
		return nil
	}
	return a.report.damage()
}

func zipDamage(list []zip.Damage) []Damage {
	var out []Damage
	for _, d := range list {
		kind := DamageEntry
		switch d.Kind {
		case zip.DirectoryUnusable:
			kind = DamageDirectory
		case zip.SkippedBytes:
			kind = DamageSkippedBytes
		case zip.Truncated:
			kind = DamageTruncated
		case zip.SearchCut:
			kind = DamageSearchCut
		}
		out = append(out, Damage{Kind: kind, Offset: d.Offset, Length: d.Length, Name: d.Name, Err: d.Err})
	}
	return out
}

// cfbDamage converts the records; paths gives the names that entries of the
// tree have as entries of the Archive.
func cfbDamage(list []cfb.Damage, paths map[*cfb.Entry]string) []Damage {
	var out []Damage
	for _, d := range list {
		kind := DamageEntry
		switch d.Kind {
		case cfb.DamagedHeader:
			kind = DamageHeader
		case cfb.Truncated:
			kind = DamageTruncated
		case cfb.DamagedTable, cfb.DamagedMiniStream:
			kind = DamageTable
		case cfb.DamagedDirectory:
			kind = DamageDirectory
		case cfb.BadLink, cfb.OrphanedEntry:
			kind = DamageLink
		case cfb.SearchCut:
			kind = DamageSearchCut
		}
		name, ok := paths[d.Entry]
		if !ok {
			name = d.Name
		}
		out = append(out, Damage{Kind: kind, Offset: d.Offset, Length: d.Length, Name: name, Err: d.Err})
	}
	return out
}

func (c *cfbEntries) damage() []Damage { return slices.Clone(c.found) }
func (z *zipEntries) damage() []Damage { return zipDamage(z.r.Damage()) }
func (z *zipStream) damage() []Damage  { return zipDamage(z.r.Damage()) }
