package flatebits

// Run is some literals followed by a match.
type Run struct {
	Lits         uint32
	Length, Dist uint16 // the length less 3, the distance less 1
}

// Tokens is what flatecore.Block holds. It is declared here so that this
// module's parsers can add to a block without a call for each part.
type Tokens struct {
	Runs     []Run
	Lits     []byte
	Pending  uint32 // literals after the last match
	Size     int
	Counted  int // literals already in LitFreq
	LitFreq  [NumLit]uint32
	DistFreq [NumDist]uint32
}

// TokensOf returns the tokens of a *flatecore.Block. flatecore sets it.
var TokensOf func(block any) *Tokens
