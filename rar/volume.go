package rar

import (
	"strconv"
	"strings"
)

// VolumePath returns the path of volume number of the set whose first volume is
// at first, number 0 being the first: "a.part1.rar", "a.part2.rar", ... with the
// width of the digits kept, or else "a.rar", "a.r00" to "a.r99", "a.s00" and so
// on. It returns "" for a negative number or one the names cannot express, and
// for a first that does not end in ".rar".
func VolumePath(first string, number int) string {
	if number < 0 || len(first) < 4 || !strings.EqualFold(first[len(first)-4:], ".rar") {
		return ""
	}
	if number == 0 {
		return first
	}
	stem := first[:len(first)-4]
	digits := len(stem)
	for digits > 0 && stem[digits-1] >= '0' && stem[digits-1] <= '9' {
		digits--
	}
	if width := len(stem) - digits; width > 0 && digits >= 5 && strings.EqualFold(stem[digits-5:digits], ".part") {
		n, err := strconv.Atoi(stem[digits:])
		if err != nil || n > 1<<30 || number > 1<<30 {
			return ""
		}
		s := strconv.Itoa(n + number)
		return stem[:digits] + strings.Repeat("0", max(0, width-len(s))) + s + first[len(first)-4:]
	}
	n := number - 1
	if n >= ('z'-'r'+1)*100 {
		return ""
	}
	// The letters follow the case of the extension.
	letter := first[len(first)-3] + byte(n/100)
	return first[:len(first)-3] + string([]byte{letter, '0' + byte(n/10%10), '0' + byte(n%10)})
}
