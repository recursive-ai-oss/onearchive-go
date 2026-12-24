package core

import (
	"math"
	"math/bits"
)

// Unlimited, or any negative value, switches a limit off.
const Unlimited = -1

// The values a zero field of Limits stands for.
const (
	DefaultMaxEntries        = 100_000
	DefaultMaxTotalSize      = 1 << 30
	DefaultMaxExpansionRatio = 1000
	DefaultMaxNameLength     = 4096
	DefaultMaxNameDepth      = 64
)

// ReworkWeight is how often a byte of compressed data that is decoded again, or
// that decodes to output no entry holds, counts against MaxTotalSize: decoding
// can cost far more than what it produces.
const ReworkWeight = 32

// ratioFloor is the output below which the expansion ratio is not judged: small
// inputs legitimately expand by more than the limit.
const ratioFloor = 32 << 20

// Limits bounds what input may make a reader or decoder do. In every field zero
// means the default and a negative value, such as Unlimited, means no limit, so
// the zero Limits is the safe default and one field can be raised alone.
// Zero is never a bound itself: the smallest limit is 1.
type Limits struct {
	// MaxEntries is the most entries an archive may hold. Default 100,000.
	MaxEntries int64
	// MaxEntrySize is the largest expanded size of one entry. By default only
	// MaxTotalSize bounds it.
	MaxEntrySize int64
	// MaxTotalSize is the largest expanded size of all entries together, or of
	// a single compressed stream. Default 1 GiB.
	MaxTotalSize int64
	// MaxExpansionRatio is the most bytes of output per byte of compressed
	// input, judged once output passes 32 MiB. Default 1000.
	MaxExpansionRatio int64
	// MaxNameLength is the longest entry name or link target, in bytes.
	// Default 4096.
	MaxNameLength int
	// MaxNameDepth is the most path components in an entry name. Default 64.
	MaxNameDepth int
	// MaxWindowSize is the largest window or dictionary a decoder will
	// allocate. The default depends on the format.
	MaxWindowSize int64
	// MaxMemory is the largest model memory a decoder will allocate, for formats
	// such as PPMd whose input chooses it. The default depends on the format.
	MaxMemory int64
}

// Resolve turns a limit field into the bound to compare against: def for zero,
// math.MaxInt64 for a negative value, else v.
func Resolve(v, def int64) int64 {
	if v == 0 {
		v = def
	}
	if v < 0 {
		return math.MaxInt64
	}
	return v
}

// Clamp converts a size read from input, saturating at math.MaxInt64.
func Clamp(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

func check(format, entry, limit string, value uint64, max int64) error {
	// math.MaxInt64 means no limit, so it admits even larger unsigned values.
	if max != math.MaxInt64 && value > uint64(max) {
		return &LimitError{Format: format, Entry: entry, Limit: limit, Max: max, Value: Clamp(value)}
	}
	return nil
}

// CheckEntries checks an entry count, declared or reached.
func CheckEntries(l Limits, format string, n uint64) error {
	return check(format, "", "MaxEntries", n, Resolve(l.MaxEntries, DefaultMaxEntries))
}

// CheckName checks the length and depth of an entry name. Both '/' and '\\'
// separate components; empty and "." components do not count.
func CheckName(l Limits, format, name string) error {
	// The name is left out of the length error: it is what is too long.
	if err := CheckNameLength(l, format, len(name)); err != nil {
		return err
	}
	depth, start := 0, 0
	for i := 0; i <= len(name); i++ {
		if i == len(name) || name[i] == '/' || name[i] == '\\' {
			if c := name[start:i]; c != "" && c != "." {
				depth++
			}
			start = i + 1
		}
	}
	return CheckDepth(l, format, name, depth)
}

// CheckNameLength checks a name or link target length before it is read.
func CheckNameLength(l Limits, format string, n int) error {
	return check(format, "", "MaxNameLength", uint64(n), Resolve(int64(l.MaxNameLength), DefaultMaxNameLength))
}

// CheckDepth checks the depth of an entry in a tree, for formats that store
// one.
func CheckDepth(l Limits, format, entry string, depth int) error {
	return check(format, entry, "MaxNameDepth", uint64(depth), Resolve(int64(l.MaxNameDepth), DefaultMaxNameDepth))
}

// AddSize checks one entry's declared expanded size and adds it to *total,
// which starts at zero and must only be changed by AddSize.
func AddSize(l Limits, format, entry string, size uint64, total *int64) error {
	if err := check(format, entry, "MaxEntrySize", size, Resolve(l.MaxEntrySize, Unlimited)); err != nil {
		return err
	}
	sum, carry := bits.Add64(uint64(*total), size, 0)
	if carry != 0 {
		sum = math.MaxUint64
	}
	if err := check(format, entry, "MaxTotalSize", sum, Resolve(l.MaxTotalSize, DefaultMaxTotalSize)); err != nil {
		return err
	}
	*total = Clamp(sum)
	return nil
}

// CheckWindow checks a window or dictionary size before it is allocated. def is
// the format's default.
func CheckWindow(l Limits, format string, size uint64, def int64) error {
	return check(format, "", "MaxWindowSize", size, Resolve(l.MaxWindowSize, def))
}

// CheckMemory checks a decoder's model memory before it is allocated. def is the
// format's default.
func CheckMemory(l Limits, format string, size uint64, def int64) error {
	return check(format, "", "MaxMemory", size, Resolve(l.MaxMemory, def))
}

// Meter counts the output of one decoded stream against the size and ratio
// limits. It is not safe for concurrent use.
type Meter struct {
	format, entry string
	sizeLimit     string
	max, ratio    int64
	produced      int64
}

// NewMeter returns a meter for one stream or entry. MaxEntrySize applies if
// entry is not empty.
func NewMeter(l Limits, format, entry string) Meter {
	m := Meter{
		format: format, entry: entry,
		sizeLimit: "MaxTotalSize",
		max:       Resolve(l.MaxTotalSize, DefaultMaxTotalSize),
		ratio:     Resolve(l.MaxExpansionRatio, DefaultMaxExpansionRatio),
	}
	if e := Resolve(l.MaxEntrySize, Unlimited); entry != "" && e < m.max {
		m.sizeLimit, m.max = "MaxEntrySize", e
	}
	return m
}

// Room returns how many more bytes of output the size limit allows.
func (m *Meter) Room() int64 { return m.max - m.produced }

// Add records n bytes of output, produced when consumed bytes of compressed
// input had been used in all. A decoder calls it before handing the bytes to
// its caller.
func (m *Meter) Add(n int, consumed int64) error {
	if int64(n) > m.Room() {
		return check(m.format, m.entry, m.sizeLimit, uint64(m.produced)+uint64(n), m.max)
	}
	m.produced += int64(n)
	if m.produced > ratioFloor && m.ratio != math.MaxInt64 {
		hi, allowed := bits.Mul64(uint64(max(consumed, 0)), uint64(m.ratio))
		if hi == 0 && uint64(m.produced) > allowed {
			return &LimitError{Format: m.format, Entry: m.entry, Limit: "MaxExpansionRatio",
				Max: m.ratio, Value: m.produced / max(consumed, 1)}
		}
	}
	return nil
}
