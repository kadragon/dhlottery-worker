// Package format renders KRW amounts as the ko-KR locale does
// (e.g. 20000 -> "20,000원").
package format

import "strconv"

// Currency formats an amount with thousands separators and the 원 unit.
func Currency(n int) string {
	return koreanNumber(n) + "원"
}

// koreanNumber formats an integer with comma thousands separators, matching
// JavaScript's Number.prototype.toLocaleString("ko-KR") for integer values.
func koreanNumber(n int) string {
	neg := n < 0
	s := strconv.Itoa(n)
	if neg {
		s = s[1:]
	}

	// Insert a comma every three digits from the right.
	groups := (len(s) - 1) / 3
	if groups == 0 {
		if neg {
			return "-" + s
		}
		return s
	}

	out := make([]byte, 0, len(s)+groups)
	lead := len(s) % 3
	if lead == 0 {
		lead = 3
	}
	out = append(out, s[:lead]...)
	for i := lead; i < len(s); i += 3 {
		out = append(out, ',')
		out = append(out, s[i:i+3]...)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}
