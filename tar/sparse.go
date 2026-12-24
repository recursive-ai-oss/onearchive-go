package tar

import (
	"context"
	"strings"

	"recursiveai.org/go/onearchive/internal/core"
)

// sparse reads the sparse map of e, if it has one, and checks it (GNU tar
// manual, "Storing Sparse Files"). *content is the stored size on entry and the
// data bytes left in the source on return.
func (r *Reader) sparse(ctx context.Context, p *pending, e *Entry, content *int64) error {
	bad := func(what string) error { return r.formatError(e.Offset, e.Name, what) }
	var realSize int64
	switch {
	case e.Type == TypeGNUSparse:
		e.Sparse = SparseOldGNU
		var ok bool
		realSize, ok = parseNumber(r.block[483:495])
		if !ok || realSize < 0 {
			return bad("the real size of a sparse file")
		}
		if err := r.oldSparse(ctx, e); err != nil {
			return err
		}
	case hasSparseRecords(p.records):
		major, minor := e.PaxRecords["GNU.sparse.major"], e.PaxRecords["GNU.sparse.minor"]
		sizeKey := "GNU.sparse.size"
		switch {
		case major != "" || minor != "":
			if major != "1" || minor != "0" {
				return &UnsupportedError{Format: formatName, Entry: e.Name, Feature: "sparse format version"}
			}
			e.Sparse, sizeKey = SparsePAX10, "GNU.sparse.realsize"
		case e.PaxRecords["GNU.sparse.map"] != "":
			e.Sparse = SparsePAX01
		default:
			e.Sparse = SparsePAX00
		}
		var ok bool
		if realSize, ok = parseDecimal(e.PaxRecords[sizeKey]); !ok {
			return bad("the real size of a sparse file")
		}
		var err error
		switch e.Sparse {
		case SparsePAX00:
			err = r.sparse00(p.records, e)
		case SparsePAX01:
			err = r.sparse01(e)
		default:
			err = r.sparse10(ctx, e, content)
		}
		if err != nil {
			return err
		}
		if v, ok := e.PaxRecords["GNU.sparse.numblocks"]; ok && e.Sparse != SparsePAX10 {
			if n, ok := parseDecimal(v); !ok || n != int64(len(e.SparseRegions)) {
				return bad("as many sparse regions as GNU.sparse.numblocks says")
			}
		}
	default:
		return nil
	}

	var end, sum int64
	for _, g := range e.SparseRegions {
		if g.Offset < end || g.Length < 0 || g.Offset > realSize || g.Length > realSize-g.Offset {
			return bad("sparse regions in order and inside the file")
		}
		end = g.Offset + g.Length
		sum += g.Length
	}
	if sum != *content {
		return bad("sparse regions that add up to the stored size")
	}
	if e.SparseRegions == nil {
		e.SparseRegions = []SparseRegion{}
	}
	e.Size, e.StoredSize = realSize, sum
	return nil
}

func hasSparseRecords(records []record) bool {
	for _, rec := range records {
		if strings.HasPrefix(rec.key, "GNU.sparse.") && rec.key != "GNU.sparse.name" {
			return true
		}
	}
	return false
}

func (r *Reader) checkRegions(n int64) error {
	maximum := core.Resolve(r.cfg.maxSparse, defaultMaxSparseRegions)
	if n > maximum {
		return &LimitError{Format: formatName, Limit: "MaxSparseRegions", Max: maximum, Value: n}
	}
	return nil
}

func (r *Reader) addRegion(e *Entry, offset, length int64) error {
	if err := r.checkRegions(int64(len(e.SparseRegions)) + 1); err != nil {
		return err
	}
	e.SparseRegions = append(e.SparseRegions, SparseRegion{offset, length})
	return nil
}

// oldSparse reads the map of an old GNU header: four regions in the header and
// 21 in each extension block.
func (r *Reader) oldSparse(ctx context.Context, e *Entry) error {
	fields, more := r.block[386:482], r.block[482] != 0
	for {
		for ; len(fields) >= 24 && fields[0] != 0; fields = fields[24:] {
			offset, ok1 := parseNumber(fields[0:12])
			length, ok2 := parseNumber(fields[12:24])
			if !ok1 || !ok2 {
				return r.formatError(e.Offset, e.Name, "a sparse map")
			}
			if err := r.addRegion(e, offset, length); err != nil {
				return err
			}
		}
		if !more {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.countHidden(blockSize); err != nil {
			return err
		}
		if err := r.readFull(r.block[:], "a sparse map extension block"); err != nil {
			return err
		}
		fields, more = r.block[:504], r.block[504] != 0
	}
}

// sparse00 takes the map from repeated offset and numbytes records.
func (r *Reader) sparse00(records []record, e *Entry) error {
	offset := int64(-1)
	for _, rec := range records {
		isOffset := rec.key == "GNU.sparse.offset"
		if !isOffset && rec.key != "GNU.sparse.numbytes" {
			continue
		}
		n, ok := parseDecimal(rec.value)
		if !ok || isOffset != (offset < 0) {
			return r.formatError(e.Offset, e.Name, "pairs of sparse offset and numbytes records")
		}
		if isOffset {
			offset = n
			continue
		}
		if err := r.addRegion(e, offset, n); err != nil {
			return err
		}
		offset = -1
	}
	if offset >= 0 {
		return r.formatError(e.Offset, e.Name, "pairs of sparse offset and numbytes records")
	}
	return nil
}

// sparse01 takes the map from the comma-separated GNU.sparse.map record.
func (r *Reader) sparse01(e *Entry) error {
	m := e.PaxRecords["GNU.sparse.map"]
	count := int64(strings.Count(m, ",")) + 1
	if err := r.checkRegions(count / 2); err != nil {
		return err
	}
	bad := r.formatError(e.Offset, e.Name, "a sparse map")
	if count%2 != 0 {
		return bad
	}
	e.SparseRegions = make([]SparseRegion, 0, count/2)
	for m != "" {
		var a, b string
		a, m, _ = strings.Cut(m, ",")
		b, m, _ = strings.Cut(m, ",")
		offset, ok1 := parseDecimal(a)
		length, ok2 := parseDecimal(b)
		if !ok1 || !ok2 {
			return bad
		}
		e.SparseRegions = append(e.SparseRegions, SparseRegion{offset, length})
	}
	return nil
}

// sparse10 reads the map at the start of the content: decimal numbers, one a
// line, the count of regions first, padded to a whole block.
func (r *Reader) sparse10(ctx context.Context, e *Entry, content *int64) error {
	bad := func() error { return r.formatError(e.Offset, e.Name, "a sparse map") }
	var block []byte
	var digits []byte
	number := func() (int64, error) {
		digits = digits[:0]
		for {
			if len(block) == 0 {
				if *content < blockSize {
					return 0, bad()
				}
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				if err := r.countHidden(blockSize); err != nil {
					return 0, err
				}
				if err := r.readFull(r.block[:], "a sparse map"); err != nil {
					return 0, err
				}
				*content -= blockSize
				block = r.block[:]
			}
			c := block[0]
			block = block[1:]
			if c == '\n' {
				n, ok := parseDecimal(string(digits))
				if !ok {
					return 0, bad()
				}
				return n, nil
			}
			if len(digits) == 20 {
				return 0, bad()
			}
			digits = append(digits, c)
		}
	}
	count, err := number()
	if err != nil {
		return err
	}
	if err := r.checkRegions(count); err != nil {
		return err
	}
	for ; count > 0; count-- {
		offset, err := number()
		if err != nil {
			return err
		}
		length, err := number()
		if err != nil {
			return err
		}
		e.SparseRegions = append(e.SparseRegions, SparseRegion{offset, length})
	}
	return nil
}
