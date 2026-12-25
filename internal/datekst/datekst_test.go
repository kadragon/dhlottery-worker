package datekst

import (
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return parsed
}

func TestCalculatePreviousWeekRange(t *testing.T) {
	// Monday 10:00 KST -> previous week Mon 2025-12-08 .. Sun 2025-12-14.
	r := CalculatePreviousWeekRange(mustTime(t, "2025-12-15T10:00:00+09:00"))
	if r.StartDate != "2025-12-08" {
		t.Errorf("StartDate = %q, want 2025-12-08", r.StartDate)
	}
	if r.EndDate != "2025-12-14" {
		t.Errorf("EndDate = %q, want 2025-12-14", r.EndDate)
	}
}

func TestCalculatePreviousWeekRangeBoundaries(t *testing.T) {
	for _, c := range []struct{ in, start, end string }{
		{"2025-12-15T00:00:00+09:00", "2025-12-08", "2025-12-14"}, // the week turns at Monday 00:00 KST
		{"2025-12-14T23:59:59+09:00", "2025-12-01", "2025-12-07"},
		{"2026-01-05T10:00:00+09:00", "2025-12-29", "2026-01-04"},
	} {
		if r := CalculatePreviousWeekRange(mustTime(t, c.in)); r.StartDate != c.start || r.EndDate != c.end {
			t.Errorf("%s: week = %s..%s, want %s..%s", c.in, r.StartDate, r.EndDate, c.start, c.end)
		}
	}
}

func TestNextSaturdayKst(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"monday", "2025-12-15T10:00:00+09:00", "2025-12-20"},
		{"saturday today", "2025-12-20T10:00:00+09:00", "2025-12-20"},
		{"sunday", "2025-12-21T10:00:00+09:00", "2025-12-27"},
		{"late saturday KST", "2025-12-20T18:00:00+09:00", "2025-12-20"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NextSaturdayKst(mustTime(t, c.in)); got != c.want {
				t.Errorf("NextSaturdayKst = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAddDaysToYmd(t *testing.T) {
	cases := []struct {
		in   string
		days int
		want string
	}{
		{"2025-12-28", 7, "2026-01-04"},
		{"2025-01-30", 2, "2025-02-01"},
		{"2026-02-19", 7, "2026-02-26"},
	}
	for _, c := range cases {
		if got := AddDaysToYmd(c.in, c.days); got != c.want {
			t.Errorf("AddDaysToYmd(%q,%d) = %q, want %q", c.in, c.days, got, c.want)
		}
	}
}

func TestParseYmd(t *testing.T) {
	for _, in := range []string{"2025-12-28", "20251228"} {
		if got, err := ParseYmd(in); err != nil || got != "2025-12-28" {
			t.Errorf("ParseYmd(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "foo", "--", "2025-12", "2025-2-1", "2025-02-30", "2025.12.28"} {
		if got, err := ParseYmd(in); err == nil {
			t.Errorf("ParseYmd(%q) = %q, want an error", in, got)
		}
	}
}

func TestAddYearsAndDays(t *testing.T) {
	cases := []struct {
		in    string
		years int
		days  int
		want  string
	}{
		{"2025-12-20", 1, 1, "2026-12-21"},
		{"2024-02-29", 1, 0, "2025-03-01"},
		{"2024-02-29", 1, 1, "2025-03-02"},
		{"2025-12-31", 1, 1, "2027-01-01"},
	}
	for _, c := range cases {
		if got := AddYearsAndDays(c.in, c.years, c.days); got != c.want {
			t.Errorf("AddYearsAndDays(%q,%d,%d) = %q, want %q", c.in, c.years, c.days, got, c.want)
		}
	}
}

func TestFormatKstYmd(t *testing.T) {
	// 2025-12-20T18:00 KST = 2025-12-20T09:00Z; in KST the date is 2025-12-20.
	if got := FormatKstYmd(mustTime(t, "2025-12-20T18:00:00+09:00")); got != "2025-12-20" {
		t.Errorf("FormatKstYmd = %q, want 2025-12-20", got)
	}
}

func TestFormatKstDateTime(t *testing.T) {
	// 23:30 UTC crosses into the next KST day.
	if got := FormatKstDateTime(mustTime(t, "2026-10-11T23:30:00Z")); got != "2026-10-12 08:30" {
		t.Errorf("FormatKstDateTime = %q, want 2026-10-12 08:30", got)
	}
}
