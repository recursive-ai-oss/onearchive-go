package zstdcore

import "testing"

func TestWindowOutOfRange(t *testing.T) {
	p, err := LevelParameters(3, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range []int{-1, 0, MaxDistance, MaxDistance + 1} {
		ok := window >= 0 && window <= MaxDistance
		f := MatchFinder{Window: window}
		if err := f.Reset(p); (err == nil) != ok {
			t.Errorf("MatchFinder, Window %d: %v", window, err)
		}
		l := LongMatcher{Window: window}
		if err := l.Reset(LongParameters{}, 20, -1); (err == nil) != ok {
			t.Errorf("LongMatcher, Window %d: %v", window, err)
		}
	}
}
