package lzmacore

// The model of the LZMA specification: what is predicted, the states between
// symbols and the sizes of it all.
const (
	// ProbInit is the value of a probability that has coded nothing: even
	// odds, in 11 bits.
	ProbInit = 1 << 10

	NumStates        = 12 // values of State
	NumLiteralStates = 7  // the States that follow a literal
	MaxPosStates     = 16 // position states with pb = 4
	MinMatch         = 2
	MaxMatch         = 273
	NumLengthStates  = 4  // lengths with a distance slot tree of their own
	EndPosModel      = 14 // first distance slot coded with direct bits
	AlignBits        = 4  // modelled low bits of a far distance
	// LiteralSize is the number of probabilities of one literal context.
	LiteralSize = 0x300
	// MarkerDistance is the zero-based distance of the end marker.
	MarkerDistance uint32 = 0xFFFFFFFF
)

// ProbabilityCount is the number of probabilities the specification's model has
// for lc, 0 to 8, and lp, 0 to 4.
func ProbabilityCount(lc, lp int) int { return 1847 + LiteralSize<<(lc+lp) }

// State is what the model remembers of the last symbols, 0 to 11. A stream
// starts in state 0, and each symbol moves it by one of the After methods.
type State uint8

// Literal reports whether the last symbol was a literal. If it was not, the
// next literal is coded against the byte at the last distance.
func (s State) Literal() bool { return s < NumLiteralStates }

// AfterLiteral is the state following a literal.
func (s State) AfterLiteral() State {
	switch {
	case s < 4:
		return 0
	case s < 10:
		return s - 3
	}
	return s - 6
}

// AfterMatch is the state following a match at a new distance.
func (s State) AfterMatch() State {
	if s < NumLiteralStates {
		return 7
	}
	return 10
}

// AfterRep is the state following a repeated match of two bytes or more.
func (s State) AfterRep() State {
	if s < NumLiteralStates {
		return 8
	}
	return 11
}

// AfterShortRep is the state following a repeat of the one byte at the last
// distance.
func (s State) AfterShortRep() State {
	if s < NumLiteralStates {
		return 9
	}
	return 11
}

// LengthModel predicts a match length less MinMatch: 0 to 7 in the Low tree of
// the position state, 8 to 15 in its Mid tree, 16 to 271 in High. Choice and
// Choice2 say which.
type LengthModel struct {
	Choice, Choice2 uint16
	Low, Mid        [MaxPosStates][8]uint16
	High            [256]uint16
}

// Model is every probability of an LZMA stream, named as in the specification.
// Reset it before use.
type Model struct {
	// IsMatch and IsRep0Long are indexed by State<<4 plus the position state,
	// IsRep and IsRepG0 to IsRepG2 by State.
	IsMatch    [NumStates * MaxPosStates]uint16
	IsRep0Long [NumStates * MaxPosStates]uint16
	IsRep      [NumStates]uint16
	IsRepG0    [NumStates]uint16
	IsRepG1    [NumStates]uint16
	IsRepG2    [NumStates]uint16
	// PosSlot is a tree of distance slots per length state.
	PosSlot [NumLengthStates][64]uint16
	// PosDecoders holds the reverse trees of slots 4 to 13; a slot's tree
	// starts at its base distance minus the slot.
	PosDecoders [128]uint16
	Align       [1 << AlignBits]uint16
	Length      LengthModel
	RepLength   LengthModel
	// Literal holds LiteralSize probabilities for each of the 1<<(lc+lp)
	// literal contexts.
	Literal []uint16
}

// Reset makes every probability even and sizes Literal for lc, cut to 0 to 8,
// and lp, cut to 0 to 4, reusing its memory where it can.
func (m *Model) Reset(lc, lp int) {
	m.resize(lc, lp)
	initProbs(m.IsMatch[:])
	initProbs(m.IsRep0Long[:])
	initProbs(m.IsRep[:])
	initProbs(m.IsRepG0[:])
	initProbs(m.IsRepG1[:])
	initProbs(m.IsRepG2[:])
	for i := range m.PosSlot {
		initProbs(m.PosSlot[i][:])
	}
	initProbs(m.PosDecoders[:])
	initProbs(m.Align[:])
	m.Length.reset()
	m.RepLength.reset()
	initProbs(m.Literal)
}

func (m *Model) resize(lc, lp int) {
	n := LiteralSize << (max(min(lc, 8), 0) + max(min(lp, 4), 0))
	if cap(m.Literal) < n {
		m.Literal = make([]uint16, n)
	}
	m.Literal = m.Literal[:n]
}

func (l *LengthModel) reset() {
	l.Choice, l.Choice2 = ProbInit, ProbInit
	for i := range l.Low {
		initProbs(l.Low[i][:])
		initProbs(l.Mid[i][:])
	}
	initProbs(l.High[:])
}

func initProbs(p []uint16) {
	for i := range p {
		p[i] = ProbInit
	}
}
