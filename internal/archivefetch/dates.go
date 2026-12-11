package archivefetch

import "github.com/tgsh-app/tgsh-open/internal/archivecalendar"

type dateRange struct {
	start int
	end   int
}

func parseDates(from, to, timezone string) (dateRange, error) {
	dates, err := archivecalendar.Parse(from, to, timezone)
	if err != nil {
		return dateRange{}, err
	}
	bounds := dates.Bounds()
	return dateRange{start: int(bounds.Start), end: int(bounds.End)}, nil
}
