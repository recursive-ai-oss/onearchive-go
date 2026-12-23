package flatecore

import fb "recursiveai.org/go/onearchive/internal/flatebits"

// Alphabet is one of the three alphabets of the format.
type Alphabet uint8

// The alphabets.
const (
	LiteralLengthAlphabet Alphabet = iota
	DistanceAlphabet
	CodeLengthAlphabet
)

// SymbolKind says what a decoded symbol means.
type SymbolKind uint8

// The kinds of symbol.
const (
	Invalid    SymbolKind = iota // no code, or a symbol that may not be used
	Literal                      // Value is the byte
	Length                       // Value is the smallest length
	End                          // the end of the block
	Distance                     // Value is the smallest distance
	CodeLength                   // Value is the code length symbol, 0 to 18
)

// Symbol is what a code stands for.
type Symbol struct {
	Kind  SymbolKind
	Value uint16
	// Bits is the length of the code. For an Invalid symbol it is 0 if no
	// symbol has the code.
	Bits uint8
	// ExtraBits is the number of bits after the code whose value is added to
	// Value. It is 0 for code length symbols, whose repeat counts follow RFC
	// 1951 3.2.7.
	ExtraBits uint8
}

// Table decodes one prefix code. The zero Table decodes nothing; Build may be
// called again and again, reusing its memory.
type Table struct {
	entries  []uint32
	peek     uint32 // index bits of the first level
	alphabet Alphabet
}

// Build makes the table of the canonical code (RFC 1951 3.2.2) in which symbol
// i has lengths[i] bits, 0 meaning no code. lengths may be shorter than the
// alphabet. It returns an error matching ErrFormat, and leaves the table
// decoding nothing, for more lengths than the alphabet has symbols, a length
// above MaxCodeLength (above 7 for code length symbols), an over-subscribed
// code, or an incomplete one; a code without any symbol, or with a single
// symbol of one bit, is accepted except for code length symbols, which may only
// be left without any.
func (t *Table) Build(a Alphabet, lengths []uint8) error {
	t.entries = t.entries[:0]
	var kind fb.Alphabet
	var most int
	var longest, peek uint32
	switch a {
	case LiteralLengthAlphabet:
		kind, most, longest, peek = fb.AlphaLit, NumLiteralLength, MaxCodeLength, fb.LitBits
	case DistanceAlphabet:
		kind, most, longest, peek = fb.AlphaDist, NumDistance, MaxCodeLength, fb.DistBits
	case CodeLengthAlphabet:
		kind, most, longest, peek = fb.AlphaCL, NumCodeLength, fb.CLBits, fb.CLBits
	default:
		return invalid("a known alphabet")
	}
	if len(lengths) > most {
		return invalid("no more code lengths than the alphabet has symbols")
	}
	for _, l := range lengths {
		if uint32(l) > longest {
			return invalid("shorter code lengths")
		}
	}
	entries, ok := fb.BuildTable(t.entries, lengths, peek, kind)
	if !ok {
		return invalid("a code that is neither over-subscribed nor incomplete")
	}
	t.entries, t.peek, t.alphabet = entries, peek, a
	return nil
}

// Lookup decodes the code at the front of next, whose least significant bit is
// the first of the stream. It looks at no more than MaxCodeLength bits; the
// caller checks that Symbol.Bits of them were really there.
func (t *Table) Lookup(next uint32) Symbol {
	if len(t.entries) == 0 {
		return Symbol{}
	}
	e := t.entries[next&(1<<t.peek-1)]
	var first uint32
	if e&fb.EntLink != 0 {
		first = t.peek
		e = t.entries[e>>16+next>>t.peek&(1<<(e>>8&15)-1)]
	}
	n := e >> 8 & 15
	s := Symbol{Value: uint16(e >> 16), Bits: uint8(first + n)}
	if n > 0 {
		s.ExtraBits = uint8(e&63 - n)
	}
	switch {
	case e&fb.EntLiteral != 0:
		s.Kind = Literal
	case e&fb.EntEnd != 0:
		s.Kind, s.Value = End, 0
	case e&fb.EntExcept != 0:
		s.Value = 0
	case t.alphabet == LiteralLengthAlphabet:
		s.Kind = Length
	case t.alphabet == DistanceAlphabet:
		s.Kind = Distance
	default:
		s.Kind = CodeLength
	}
	return s
}

// String returns the name of the value: "literal/length", "distance" or "code length",
// or "unknown" for a value that is none of the constants.
func (a Alphabet) String() string {
	names := [...]string{"literal/length", "distance", "code length"}
	if int(a) < len(names) {
		return names[a]
	}
	return "unknown"
}

// String returns the name of the value: "invalid", "literal", "length", "end", "distance" or "code length",
// or "unknown" for a value that is none of the constants.
func (k SymbolKind) String() string {
	names := [...]string{"invalid", "literal", "length", "end", "distance", "code length"}
	if int(k) < len(names) {
		return names[k]
	}
	return "unknown"
}
