package archivefetch

import (
	"testing"
	"time"
)

func TestDateRange(t *testing.T) {
	for _, test := range []struct {
		day, zone, start, end string
	}{
		{"2026-03-08", "America/New_York", "2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z"},
		{"2026-11-01", "America/New_York", "2026-11-01T04:00:00Z", "2026-11-02T05:00:00Z"},
		{"2018-11-04", "America/Sao_Paulo", "2018-11-04T03:00:00Z", "2018-11-05T02:00:00Z"},
		{"2036-12-31", "Australia/Sydney", "2036-12-30T13:00:00Z", "2036-12-31T13:00:00Z"},
	} {
		t.Run(test.day, func(t *testing.T) {
			dates, err := parseDates(test.day, test.day, test.zone)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Unix(int64(dates.start), 0).UTC().Format(time.RFC3339)
			end := time.Unix(int64(dates.end), 0).UTC().Format(time.RFC3339)
			if start != test.start || end != test.end {
				t.Fatalf("UTC interval = [%s, %s), want [%s, %s)", start, end, test.start, test.end)
			}
		})
	}
}

func TestDateRangeValidation(t *testing.T) {
	for _, test := range []struct{ from, to, zone string }{
		{"2026-08-03", "2026-08-02", "UTC"},
		{"2026-8-02", "2026-08-05", "UTC"},
		{"2026-02-29", "2026-03-01", "UTC"},
		{"2026-08-02", "2026-08-05", "invalid"},
		{"2026-08-02", "2026-08-05", "Local"},
		{"1901-12-13", "1901-12-14", "UTC"},
		{"2038-01-18", "2038-01-19", "UTC"},
		{"2011-12-30", "2011-12-30", "Pacific/Apia"},
	} {
		if _, err := parseDates(test.from, test.to, test.zone); err == nil {
			t.Errorf("accepted invalid range: %+v", test)
		}
	}
}
