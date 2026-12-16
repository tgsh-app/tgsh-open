// Package archivecalendar converts inclusive archive dates to UTC intervals.
package archivecalendar

import (
	"errors"
	"math"
	"time"
)

// Interval is half-open and expressed in Unix seconds.
type Interval struct {
	Start int64 `json:"start_utc"`
	End   int64 `json:"end_utc"`
}

const Layout = "2006-01-02"

type Range struct {
	First, Last time.Time // Civil dates represented at midnight UTC for iteration.
	location    *time.Location
}

func Parse(from, to, timezone string) (Range, error) {
	return parse(from, to, timezone, false)
}

// ParseForPlan also accepts a range consisting only of a skipped civil date.
func ParseForPlan(from, to, timezone string) (Range, error) {
	return parse(from, to, timezone, true)
}

func parse(from, to, timezone string, allowSkipped bool) (Range, error) {
	first, err := time.Parse(Layout, from)
	if err != nil || first.Format(Layout) != from {
		return Range{}, errors.New("--from must be a YYYY-MM-DD date")
	}
	last, err := time.Parse(Layout, to)
	if err != nil || last.Format(Layout) != to {
		return Range{}, errors.New("--to must be a YYYY-MM-DD date")
	}
	if last.Before(first) {
		return Range{}, errors.New("--to must be on or after --from")
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || timezone == "" || timezone == "Local" {
		return Range{}, errors.New("--timezone must name an IANA time zone")
	}

	r := Range{First: first, Last: last, location: loc}
	bounds := r.Bounds()
	if bounds.Start < math.MinInt32 || bounds.End > math.MaxInt32 {
		return Range{}, errors.New("date range is outside signed 32-bit Telegram Unix seconds")
	}
	if bounds.Start > bounds.End || bounds.Start == bounds.End && !allowSkipped || bounds.End == 0 {
		return Range{}, errors.New("date range must have positive duration and a nonzero Telegram end offset")
	}
	return r, nil
}

func (r Range) Bounds() Interval {
	return r.bounds(r.First, r.Last)
}

func (r Range) Day(day time.Time) Interval {
	return r.bounds(day, day)
}

func (r Range) bounds(first, last time.Time) Interval {
	return Interval{Start: dayBoundary(first, r.location).Unix(),
		End: dayBoundary(last.AddDate(0, 0, 1), r.location).Unix()}
}

// dayBoundary finds the first instant at or after the requested local midnight.
// Go's time.Date can choose either side of a transition at midnight.
func dayBoundary(day time.Time, loc *time.Location) time.Time {
	for t := day.Add(-24 * time.Hour).In(loc); ; {
		_, offset := t.Zone()
		nextZone := nextTransition(t)
		midnight := day.Add(-time.Duration(offset) * time.Second)
		if !midnight.After(t) {
			return t
		}
		if nextZone.IsZero() || midnight.Before(nextZone) {
			return midnight
		}
		t = nextZone
	}
}

func nextTransition(t time.Time) time.Time {
	_, next := t.ZoneBounds()
	if !next.IsZero() && !next.After(t) {
		// POSIX rules can report the end of a leap year's final zone
		// one day early. Recheck the offset at the next UTC year.
		return time.Date(t.UTC().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC).In(t.Location())
	}
	return next
}

// UniqueMidnights requires exactly one instant for each boundary a daily
// update would use. Offline reports can still describe skipped dates.
func (r Range) UniqueMidnights() bool {
	for day := r.First; !day.After(r.Last.AddDate(0, 0, 1)); day = day.AddDate(0, 0, 1) {
		matches := 0
		for t := day.Add(-24 * time.Hour).In(r.location); !t.After(day.Add(24 * time.Hour)); {
			_, offset := t.Zone()
			next := nextTransition(t)
			candidate := day.Add(-time.Duration(offset) * time.Second)
			if !candidate.Before(t) && (next.IsZero() || candidate.Before(next)) {
				matches++
			}
			if next.IsZero() {
				break
			}
			t = next
		}
		if matches != 1 {
			return false
		}
	}
	return true
}
