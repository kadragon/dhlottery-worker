// Package datekst provides KST (UTC+9) aware date helpers.
//
// The instant is shifted by the KST offset and read with UTC field accessors,
// reproducing the getUTC* arithmetic of the original implementation.
package datekst

import (
	"strings"
	"time"
)

const (
	kstOffset = 9 * time.Hour
	oneDay    = 24 * time.Hour
)

// PreviousWeekRange is a Monday..Sunday week, both days inclusive, in KST.
type PreviousWeekRange struct {
	StartDate string // YYYY-MM-DD
	EndDate   string // YYYY-MM-DD
}

// FormatKstYmd formats an instant as YYYY-MM-DD in KST.
func FormatKstYmd(t time.Time) string {
	return t.Add(kstOffset).UTC().Format(time.DateOnly)
}

// FormatKstDateTime formats an instant as "YYYY-MM-DD HH:MM" in KST.
func FormatKstDateTime(t time.Time) string {
	return t.Add(kstOffset).UTC().Format("2006-01-02 15:04")
}

// CalculatePreviousWeekRange returns the KST week before the one now is in.
func CalculatePreviousWeekRange(now time.Time) PreviousWeekRange {
	dow := int(now.Add(kstOffset).UTC().Weekday()) // 0=Sun .. 6=Sat in the KST-shifted frame
	thisMonday := AddDaysToYmd(FormatKstYmd(now), -((dow + 6) % 7))
	return PreviousWeekRange{
		StartDate: AddDaysToYmd(thisMonday, -7),
		EndDate:   AddDaysToYmd(thisMonday, -1),
	}
}

// NextSaturdayKst returns the next Saturday (today if already Saturday) in KST,
// formatted as YYYY-MM-DD. Lottery draws happen Saturdays 20:00 KST.
func NextSaturdayKst(now time.Time) string {
	kstNow := now.Add(kstOffset).UTC()
	dow := int(kstNow.Weekday())

	var daysUntilSaturday int
	switch dow {
	case 6:
		daysUntilSaturday = 0
	case 0:
		daysUntilSaturday = 6
	default:
		daysUntilSaturday = 6 - dow
	}

	nextSaturday := now.Add(time.Duration(daysUntilSaturday) * oneDay)
	return FormatKstYmd(nextSaturday)
}

// ParseYmd accepts only YYYY-MM-DD or YYYYMMDD and returns YYYY-MM-DD.
func ParseYmd(date string) (string, error) {
	layout := time.DateOnly
	if len(date) == len("20060102") {
		layout = "20060102"
	}
	t, err := time.Parse(layout, date)
	if err != nil {
		return "", err
	}
	return t.Format(time.DateOnly), nil
}

// ParseCheckpointYmd preserves the legacy tolerance for misplaced dashes
// in stored dates. External dates must use ParseYmd directly.
func ParseCheckpointYmd(date string) (string, error) {
	return ParseYmd(strings.ReplaceAll(date, "-", ""))
}

// AddDaysToYmd adds days to a YYYY-MM-DD date.
func AddDaysToYmd(date string, days int) string {
	return AddYearsAndDays(date, 0, days)
}

// AddYearsAndDays adds years and then days to a YYYY-MM-DD date. A day the
// target year lacks (Feb 29) rolls over to the next one.
func AddYearsAndDays(date string, years, days int) string {
	return mustYmd(date).AddDate(years, 0, days).Format(time.DateOnly)
}

// mustYmd panics on anything but YYYY-MM-DD: a date from outside the run must
// go through ParseYmd first.
func mustYmd(date string) time.Time {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		panic(err)
	}
	return t
}
