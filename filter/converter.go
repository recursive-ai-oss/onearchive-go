package filter

import (
	"fmt"

	"recursiveai.org/go/onearchive/internal/core"
)

// Converter transforms one stream of data in place, piece by piece. It is
// stateful: it knows how far into the stream it is, and is not safe for
// concurrent use.
type Converter interface {
	// Convert transforms the start of b and returns how many of its bytes are
	// done with. The rest, fewer than 16 bytes, is untouched: present it again
	// at the start of the next call with more data behind it. What is left at
	// the end of the stream stays as it is.
	Convert(b []byte) int
	// Reset makes the Converter ready for a new stream.
	Reset()
}

// Arch is the instruction set of a branch converter. Its value is the filter's
// ID in the xz format.
type Arch uint8

// The instruction sets.
const (
	X86      Arch = 4  // 32-bit and 64-bit x86
	PowerPC  Arch = 5  // big-endian PowerPC
	IA64     Arch = 6  // Itanium
	ARM      Arch = 7  // 32-bit ARM, little-endian instructions
	ARMThumb Arch = 8  // ARM Thumb, little-endian instructions
	SPARC    Arch = 9  // SPARC
	ARM64    Arch = 10 // 64-bit ARM
	RISCV    Arch = 11 // RISC-V
)

var arches = [...]struct {
	name  string
	align uint32
}{
	X86: {"x86", 1}, PowerPC: {"PowerPC", 4}, IA64: {"IA-64", 16}, ARM: {"ARM", 4},
	ARMThumb: {"ARM-Thumb", 2}, SPARC: {"SPARC", 4}, ARM64: {"ARM64", 4}, RISCV: {"RISC-V", 2},
}

// Alignment is what the start offset of the converter must be a multiple of:
// the size in bytes of the instructions it looks at. It is 0 if a is not one of
// the constants.
func (a Arch) Alignment() int {
	if int(a) >= len(arches) {
		return 0
	}
	return int(arches[a].align)
}

// String returns the name of the instruction set.
func (a Arch) String() string {
	if a.Alignment() == 0 {
		return fmt.Sprintf("Arch(%d)", uint8(a))
	}
	return arches[a].name
}

// Branch is a branch converter, in one direction.
type Branch struct {
	arch   Arch
	encode bool
	start  uint32
	pos    uint32 // position of the next byte, as the instructions count it
	mask   uint32 // x86: which of the three bytes before pos were opcodes left alone
}

// NewEncoder returns the converter used before compression. start is the
// address of the first byte of the stream, usually 0; it must be a multiple of
// a.Alignment().
func NewEncoder(a Arch, start uint32) (*Branch, error) { return newBranch(a, true, start) }

// NewDecoder returns the converter that undoes what NewEncoder's does with the
// same arguments.
func NewDecoder(a Arch, start uint32) (*Branch, error) { return newBranch(a, false, start) }

func newBranch(a Arch, encode bool, start uint32) (*Branch, error) {
	align := a.Alignment()
	if align == 0 {
		return nil, core.Invalid(fmt.Errorf("filter: %v is not an instruction set", a))
	}
	if start%uint32(align) != 0 {
		return nil, core.Invalid(fmt.Errorf("filter: start offset %d is not a multiple of %d, as %v needs", start, align, a))
	}
	return &Branch{arch: a, encode: encode, start: start, pos: start}, nil
}

// Reset makes the converter ready for a new stream, at its start offset.
func (f *Branch) Reset() { f.pos, f.mask = f.start, 0 }

// Convert implements Converter. It holds back an instruction that b does not
// have all of, at most 15 bytes.
func (f *Branch) Convert(b []byte) int {
	var n int
	switch f.arch {
	case X86:
		n = f.x86(b)
	case PowerPC:
		n = powerPC(b, f.pos, f.encode)
	case IA64:
		n = ia64(b, f.pos, f.encode)
	case ARM:
		n = arm(b, f.pos, f.encode)
	case ARMThumb:
		n = armThumb(b, f.pos, f.encode)
	case SPARC:
		n = sparc(b, f.pos, f.encode)
	case ARM64:
		n = arm64(b, f.pos, f.encode)
	case RISCV:
		n = riscv(b, f.pos, f.encode)
	}
	f.pos += uint32(n)
	return n
}

// relocate turns a relative target into an absolute one, or back.
func relocate(target, pc uint32, encode bool) uint32 {
	if encode {
		return target + pc
	}
	return target - pc
}
