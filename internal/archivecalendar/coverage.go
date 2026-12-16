package archivecalendar

import "sort"

// Coverage unions intervals from a single scope and returns their complement.
// It sorts intervals in place. Both results are clipped to bounds.
func Coverage(bounds Interval, intervals []Interval) (covered, gaps []Interval) {
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].Start < intervals[j].Start })
	covered, gaps = []Interval{}, []Interval{}
	for _, interval := range intervals {
		interval.Start = max(bounds.Start, interval.Start)
		interval.End = min(bounds.End, interval.End)
		if interval.Start >= interval.End {
			continue
		}
		n := len(covered)
		if n > 0 && covered[n-1].End >= interval.Start {
			last := &covered[n-1]
			last.End = max(last.End, interval.End)
		} else {
			covered = append(covered, interval)
		}
	}
	cursor := bounds.Start
	for _, interval := range covered {
		if cursor < interval.Start {
			gaps = append(gaps, Interval{Start: cursor, End: interval.Start})
		}
		cursor = interval.End
	}
	if cursor < bounds.End {
		gaps = append(gaps, Interval{Start: cursor, End: bounds.End})
	}
	return covered, gaps
}
