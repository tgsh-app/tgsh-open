package archivefetch

import (
	"errors"
	"math"
	"time"
)

type dateRange struct {
	start int
	end   int
}

func parseDates(from, to, timezone string) (dateRange, error) {
	const layout = "2006-01-02"
	first, err := time.Parse(layout, from)
	if err != nil {
		return dateRange{}, errors.New("--from must be a YYYY-MM-DD date")
	}
	last, err := time.Parse(layout, to)
	if err != nil {
		return dateRange{}, errors.New("--to must be a YYYY-MM-DD date")
	}
	if last.Before(first) {
		return dateRange{}, errors.New("--to must be on or after --from")
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || timezone == "" || timezone == "Local" {
		return dateRange{}, errors.New("--timezone must name an IANA time zone")
	}

	start := dayBoundary(first, loc).Unix()
	end := dayBoundary(last.AddDate(0, 0, 1), loc).Unix()
	if start < math.MinInt32 || end > math.MaxInt32 {
		return dateRange{}, errors.New("date range is outside signed 32-bit Telegram Unix seconds")
	}
	if start >= end || end == 0 {
		return dateRange{}, errors.New("date range must have positive duration and a nonzero Telegram end offset")
	}
	return dateRange{start: int(start), end: int(end)}, nil
}

// dayBoundary finds the first instant at or after the requested local midnight.
// Go's time.Date can choose either side of a transition at midnight.
func dayBoundary(day time.Time, loc *time.Location) time.Time {
	for t := day.Add(-24 * time.Hour).In(loc); ; {
		_, offset := t.Zone()
		_, nextZone := t.ZoneBounds()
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
