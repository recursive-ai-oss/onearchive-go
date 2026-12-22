package zip

import (
	"bytes"
	"io"
)

// charge counts bytes passed over or examined again against the budget of
// recovery. Going over it ends the archive, and is recorded as damage.
func (s *StreamReader) charge(n int64) error {
	if n > s.left {
		err := &LimitError{Format: format, Limit: "MaxRecoveryBytes", Max: s.budget, Value: s.budget - s.left + n}
		s.damage.add(Damage{Kind: SearchCut, Offset: s.in.at(), Err: err})
		return err
	}
	s.left -= n
	return nil
}

// headerHere reports whether a local header that parses is next in the input.
// One found by scanning is held to more.
func (s *StreamReader) headerHere(found bool) (bool, error) {
	b, err := s.in.peek(localLen)
	if err != nil || len(b) < localLen || le32(b) != sigLocal {
		return false, err
	}
	n, ok := localHead(b, found)
	if !ok {
		return false, nil
	}
	if b, err = s.in.peek(n); err != nil || len(b) < n {
		return false, err
	}
	if found {
		if err := s.charge(int64(n - localLen)); err != nil {
			return false, err
		}
	}
	_, ok = localFields(bytes.Clone(b), found)
	return ok, nil
}

// locate brings the input of a recovering reader to the next local header. It
// returns io.EOF where the archive ends, as it should or not.
func (s *StreamReader) locate() error {
	if !s.cfg.recovery {
		return nil
	}
	rewound := s.rewound
	s.rewound = false
	if ok, err := s.headerHere(false); ok || err != nil {
		return err
	}
	b, err := s.in.peek(4)
	if err != nil {
		return err
	}
	if len(b) == 4 && le32(b) != sigLocal && isHeaderSignature(le32(b)) {
		return io.EOF
	}
	start, central := s.in.at(), int64(-1)
	// A header that runs past the end of the input was cut off.
	b, err = s.in.peek(localLen)
	if err != nil {
		return err
	}
	cut := len(b) == localLen && le32(b) == sigLocal &&
		int(le16(b[26:]))+int(le16(b[28:])) > len(s.in.buf)-s.in.pos-localLen && s.in.err != nil

	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		if _, err := s.in.peek(4); err != nil {
			return err
		}
		data := s.in.buf[s.in.pos:]
		if len(data) < 4 {
			s.in.discard(len(data))
			break
		}
		// Pass over what cannot start a signature.
		i := bytes.IndexByte(data[:len(data)-3], 'P')
		if i != 0 {
			if i < 0 {
				i = len(data) - 3
			}
			if err := s.charge(int64(i)); err != nil {
				return err
			}
			s.in.discard(i)
			continue
		}
		switch sig := le32(data); {
		case sig == sigLocal:
			ok, err := s.headerHere(true)
			if err != nil {
				return err
			}
			if ok {
				if at := s.in.at(); at > start {
					s.damage.add(Damage{Kind: SkippedBytes, Offset: start, Length: at - start})
				}
				s.off = s.in.at()
				return nil
			}
		case isHeaderSignature(sig) && central < 0:
			central = s.in.at()
		}
		if err := s.charge(1); err != nil {
			return err
		}
		s.in.discard(1)
	}

	end := s.in.at()
	if s.count == 0 && central < 0 {
		return formatError("", start, "a local file header")
	}
	switch {
	case rewound:
		// The damaged entry is recorded, and nothing was found inside it.
	case central > start:
		s.damage.add(Damage{Kind: SkippedBytes, Offset: start, Length: central - start})
	case central == start:
	case end-start < localLen || cut:
		s.damage.add(Damage{Kind: Truncated, Offset: start, Length: end - start})
	default:
		s.damage.add(Damage{Kind: SkippedBytes, Offset: start, Length: end - start})
		s.damage.add(Damage{Kind: Truncated, Offset: end})
	}
	return io.EOF
}
