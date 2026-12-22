// Package cover chooses the content of a compression dictionary from samples,
// after Liao, Petri, Moffat and Wirth, "Effective Construction of Relative
// Lempel-Ziv Dictionaries" (WWW 2016): the samples are cut into epochs, each
// gives the segment whose substrings the most samples share, and what a chosen
// segment covers no longer counts.
package cover

import (
	"encoding/binary"
	"math"
)

const (
	merLength = 8
	segment   = 64
	tableLog  = 20
	// maxSample bounds the sample bytes examined.
	maxSample = 64 << 20
)

func mer(b []byte) uint32 {
	return uint32((binary.LittleEndian.Uint64(b) * 0x9E3779B97F4A7C15) >> (64 - tableLog))
}

// Select returns at most size bytes of content drawn from the samples, the most
// widely shared segments last, or nil if the samples hold fewer than 8 bytes.
// The result depends only on the arguments.
func Select(samples [][]byte, size int) []byte {
	var data []byte
	var ends []int
	for _, s := range samples {
		if room := maxSample - len(data); len(s) > room {
			s = s[:room]
		}
		if len(s) > 0 {
			data = append(data, s...)
			ends = append(ends, len(data))
		}
	}
	if len(data) < merLength || size <= 0 {
		return nil
	}
	// The weight of a substring is the number of samples holding it, counted
	// with a square root so that the commonest do not crowd out the rest.
	count := make([]uint32, 1<<tableLog)
	seen := make([]uint32, 1<<tableLog)
	start := 0
	for n, end := range ends {
		for i := start; i+merLength <= end; i++ {
			if h := mer(data[i:]); seen[h] != uint32(n+1) {
				seen[h] = uint32(n + 1)
				count[h]++
			}
		}
		start = end
	}
	weight := make([]uint32, 1<<tableLog)
	for h, c := range count {
		if c >= 2 {
			weight[h] = uint32(math.Sqrt(float64(uint64(c) << 16)))
		}
	}

	// positions whose substring lies inside data.
	last := len(data) - merLength + 1
	epochs := max(1, min((size+segment-1)/segment, len(data)/segment))
	span := len(data) / epochs
	inWindow := make([]uint32, 1<<tableLog)
	var chosen [][]byte
	total := 0
	for total < size {
		before := total
		for e := 0; e < epochs && total < size; e++ {
			from, to := e*span, (e+1)*span
			if e == epochs-1 {
				to = len(data)
			}
			w := min(segment, size-total, to-from)
			if w < merLength {
				continue
			}
			mers := w - merLength + 1
			var score, best uint64
			at := -1
			i := from
			for ; i < min(to, last); i++ {
				h := mer(data[i:])
				if inWindow[h] == 0 {
					score += uint64(weight[h])
				}
				inWindow[h]++
				if i >= from+mers {
					old := mer(data[i-mers:])
					if inWindow[old]--; inWindow[old] == 0 {
						score -= uint64(weight[old])
					}
				}
				if first := i - mers + 1; first >= from && score > best {
					best, at = score, first
				}
			}
			for k := max(from, i-mers); k < i; k++ {
				inWindow[mer(data[k:])] = 0
			}
			if at < 0 {
				continue
			}
			for k := at; k < at+mers; k++ {
				weight[mer(data[k:])] = 0
			}
			chosen = append(chosen, data[at:at+w])
			total += w
		}
		if total == before {
			break
		}
	}
	if total == 0 {
		// Nothing is shared: the latest data is as good a guess as any.
		return append([]byte(nil), data[max(0, len(data)-size):]...)
	}
	out := make([]byte, 0, total)
	for i := len(chosen) - 1; i >= 0; i-- {
		out = append(out, chosen[i]...)
	}
	return out
}
