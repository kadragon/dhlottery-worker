package format

import "testing"

func TestCurrency(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{0, "0원"},
		{100, "100원"},
		{1000, "1,000원"},
		{4000, "4,000원"},
		{20000, "20,000원"},
		{100000, "100,000원"},
		{1234567, "1,234,567원"},
		{2000000000, "2,000,000,000원"},
		{-100, "-100원"},
		{-1000, "-1,000원"},
		{-100000, "-100,000원"},
	}
	for _, c := range cases {
		if got := Currency(c.in); got != c.want {
			t.Errorf("Currency(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}
