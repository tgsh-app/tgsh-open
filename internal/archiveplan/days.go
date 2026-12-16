package archiveplan

import "github.com/tgsh-app/tgsh-open/internal/archivecalendar"

// ReadDays narrows exact read proposals to the granularity supported by
// archive update. Rounding outwards would authorize an extra read.
func (p Plan) ReadDays(dates archivecalendar.Range) map[string]archivecalendar.Interval {
	days := make(map[string]archivecalendar.Interval)
	if p.Version != version || p.Decision != "work" || p.Details == nil || p.Source != "open" || p.More {
		return days
	}
	for _, a := range p.Actions {
		if a.Kind != "read" {
			continue
		}
		windows, gaps := a.Windows, p.Gaps
		for d := dates.First; !d.After(dates.Last) && len(windows) > 0; d = d.AddDate(0, 0, 1) {
			day := dates.Day(d)
			for len(windows) > 0 && windows[0].End.Unix() <= day.Start {
				windows = windows[1:]
			}
			for len(gaps) > 0 && gaps[0].End.Unix() <= day.Start {
				gaps = gaps[1:]
			}
			if len(windows) > 0 && len(gaps) > 0 && day.Start < day.End && day.End != 0 && day.End <= p.Request.AsOf.Unix() &&
				containsDay(windows[0], day) && containsDay(gaps[0], day) {
				days[d.Format(archivecalendar.Layout)] = day
			}
		}
	}
	return days
}

func containsDay(window Window, day archivecalendar.Interval) bool {
	bounds := UTC(day)
	return !window.Start.After(bounds.Start) && !window.End.Before(bounds.End)
}
