package ppmd

import (
	"encoding/binary"
	"fmt"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// Variant is a version of the PPMd algorithm. The two are not compatible.
type Variant uint8

const (
	// VariantH is PPMd var.H with the range coder of 7z.
	VariantH Variant = iota
	// VariantI is PPMd var.I revision 1, as zip uses it.
	VariantI
)

// String returns "H" or "I".
func (v Variant) String() string {
	switch v {
	case VariantH:
		return "H"
	case VariantI:
		return "I"
	}
	return fmt.Sprintf("Variant(%d)", uint8(v))
}

// RestoreMethod is what variant I does when its model memory is full. Variant H
// always restarts.
type RestoreMethod uint8

const (
	// Restart discards the model and starts a new one.
	Restart RestoreMethod = iota
	// CutOff prunes the model, which compresses better and takes longer.
	CutOff
)

// The ranges and defaults of Params.
const (
	MinOrder  = 2
	MaxOrderH = 64
	MaxOrderI = 16

	MinMemoryH = 2 << 10
	MinMemoryI = 64 << 10
	MaxMemory  = 0x7FFFFF00

	DefaultOrder  = 6
	DefaultMemory = 16 << 20

	// DefaultMaxMemory is the most model memory a reader allocates unless
	// Limits.MaxMemory says otherwise.
	DefaultMaxMemory = 256 << 20
)

// Params is what PPMd data was, or is to be, compressed with. The zero value is
// variant H with the default order and memory.
type Params struct {
	Variant Variant
	// Order is the longest context, in bytes: 2 to 64 for variant H, 2 to 16
	// for variant I. Zero means DefaultOrder. 7-Zip writes at most 32.
	Order int
	// Memory is the size of the model in bytes, from MinMemoryH or MinMemoryI
	// to MaxMemory. Zero means DefaultMemory.
	Memory uint32
	// Restore applies to variant I only and must be Restart for variant H.
	Restore RestoreMethod
}

// resolve fills in the defaults and checks the ranges.
func (p Params) resolve() (Params, error) {
	if p.Order == 0 {
		p.Order = DefaultOrder
	}
	if p.Memory == 0 {
		p.Memory = DefaultMemory
	}
	maxOrder, minMemory, restore := MaxOrderH, uint32(MinMemoryH), Restart
	switch p.Variant {
	case VariantH:
	case VariantI:
		maxOrder, minMemory, restore = MaxOrderI, MinMemoryI, CutOff
	default:
		return p, core.Invalid(fmt.Errorf("ppmd: unknown variant %d", p.Variant))
	}
	switch {
	case p.Order < MinOrder || p.Order > maxOrder:
		return p, core.Invalid(fmt.Errorf("ppmd: order %d is outside %d to %d for variant %v", p.Order, MinOrder, maxOrder, p.Variant))
	case p.Memory < minMemory || p.Memory > MaxMemory:
		return p, core.Invalid(fmt.Errorf("ppmd: memory %d is outside %d to %d for variant %v", p.Memory, minMemory, uint32(MaxMemory), p.Variant))
	case p.Restore > restore:
		return p, core.Invalid(fmt.Errorf("ppmd: restore method %d is not one variant %v has", p.Restore, p.Variant))
	}
	return p, nil
}

// LevelParams returns the parameters 7-Zip uses at a compression level from 1
// (fastest) to 9 (smallest); 0 means the default, 5. For a level outside 0 to 9
// it returns parameters that are out of range themselves, so that whatever
// takes them returns an error.
func LevelParams(v Variant, level int) Params {
	if level < 0 || level > 9 {
		return Params{Variant: v, Order: -1}
	}
	if level == 0 {
		level = 5
	}
	p := Params{Variant: v, Memory: 1 << (19 + level)}
	if v == VariantI {
		p.Order = level + 3
		if level >= 7 {
			p.Restore = CutOff
		}
		return p
	}
	p.Order = [...]int{4, 4, 5, 5, 6, 8, 16, 24, 32}[level-1]
	return p
}

// ForSize returns p with no more model memory than size bytes of content can
// use: the smallest power of two from 64 KiB that is at least 16 times size,
// and for variant I at least 1 MiB, so that a zip header can express it. A
// writer that knows the size in advance saves memory on both sides with it; the
// decoder must be given the returned value. A negative size leaves p as it is.
func (p Params) ForSize(size int64) Params {
	if size < 0 {
		return p
	}
	if p.Memory == 0 {
		p.Memory = DefaultMemory
	}
	m := int64(64 << 10)
	if p.Variant == VariantI {
		m = 1 << 20
	}
	for m < 1<<31 && m/16 < size {
		m <<= 1
	}
	if m < int64(p.Memory) {
		p.Memory = uint32(m)
	}
	return p
}

// PropertiesSize is the length of the 7z coder properties of variant H.
const PropertiesSize = 5

// ParseProperties reads the 7z coder properties of variant H: the order, then
// the memory size, least significant byte first. b must hold exactly
// PropertiesSize bytes.
func ParseProperties(b []byte) (Params, error) {
	if len(b) != PropertiesSize {
		return Params{}, headerError(int64(min(len(b), PropertiesSize)), "5 bytes of coder properties", len(b) < PropertiesSize)
	}
	p := Params{Variant: VariantH, Order: int(b[0]), Memory: binary.LittleEndian.Uint32(b[1:])}
	if p.Order < MinOrder || p.Order > MaxOrderH {
		return Params{}, headerError(0, "an order from 2 to 64", false)
	}
	if p.Memory < MinMemoryH || p.Memory > MaxMemory {
		return Params{}, headerError(1, "a memory size from 2 KiB to 0x7FFFFF00", false)
	}
	return p, nil
}

// AppendProperties appends the 7z coder properties of p, which must be variant
// H, to dst.
func (p Params) AppendProperties(dst []byte) ([]byte, error) {
	if p.Variant != VariantH {
		return dst, fmt.Errorf("ppmd: 7z properties describe variant H, not %v", p.Variant)
	}
	p, err := p.resolve()
	if err != nil {
		return dst, err
	}
	return binary.LittleEndian.AppendUint32(append(dst, byte(p.Order)), p.Memory), nil
}

// ZipHeaderSize is the length of the header that starts a zip method 98 entry.
const ZipHeaderSize = 2

// ParseZipHeader reads the header of a zip method 98 entry (APPNOTE 5.10.4). b
// must hold exactly ZipHeaderSize bytes. A header asking for the freeze restore
// method is an UnsupportedError.
func ParseZipHeader(b []byte) (Params, error) {
	if len(b) != ZipHeaderSize {
		return Params{}, headerError(int64(min(len(b), ZipHeaderSize)), "a header of 2 bytes", len(b) < ZipHeaderSize)
	}
	v := binary.LittleEndian.Uint16(b)
	p := Params{Variant: VariantI, Order: int(v&15) + 1, Memory: (uint32(v>>4&255) + 1) << 20, Restore: RestoreMethod(v >> 12)}
	switch {
	case p.Order < MinOrder:
		return Params{}, headerError(0, "an order from 2 to 16", false)
	case v>>12 == 2:
		return Params{}, &UnsupportedError{Format: "ppmd", Feature: "the freeze restore method"}
	case v>>12 > 2:
		return Params{}, headerError(1, "a restore method from 0 to 2", false)
	}
	return p, nil
}

// AppendZipHeader appends the zip method 98 header of p to dst. p must be
// variant I with a memory size of a whole number of MiB from 1 to 256.
func (p Params) AppendZipHeader(dst []byte) ([]byte, error) {
	if p.Variant != VariantI {
		return dst, fmt.Errorf("ppmd: a zip header describes variant I, not %v", p.Variant)
	}
	p, err := p.resolve()
	if err != nil {
		return dst, err
	}
	if p.Memory%(1<<20) != 0 || p.Memory < 1<<20 || p.Memory > 256<<20 {
		return dst, fmt.Errorf("ppmd: a zip header cannot express %d bytes of memory", p.Memory)
	}
	return binary.LittleEndian.AppendUint16(dst, uint16(p.Order-1)|uint16(p.Memory>>20-1)<<4|uint16(p.Restore)<<12), nil
}

func headerError(off int64, expected string, truncated bool) error {
	e := &FormatError{Format: "ppmd", Offset: off, Expected: expected}
	if truncated {
		e.Err = io.ErrUnexpectedEOF
	}
	return e
}

// String returns the name of the value: "restart" or "cut off",
// or "unknown" for a value that is none of the constants.
func (r RestoreMethod) String() string {
	names := [...]string{"restart", "cut off"}
	if int(r) < len(names) {
		return names[r]
	}
	return "unknown"
}
