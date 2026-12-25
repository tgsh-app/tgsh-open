package assignment

import (
	"encoding/json"
	"errors"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

// Create saves a new, unstarted assignment. The session must come from the
// caller's independently verified context and its digests must match goal.
// An existing directory is never overwritten.
func Create(dir string, session Session, goal Goal) (string, error) {
	dates, err := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	if err != nil {
		return "", err
	}
	rec := Record{Schema: Schema, Session: session, Goal: goal, State: "active",
		Completed: []archivecalendar.Interval{}, Remaining: []archivecalendar.Interval{dates.Bounds()}}
	if !validRecord(rec) {
		return "", errors.New("invalid assignment")
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", err
	}
	if len(data)+1 > 64*1024 {
		return "", errors.New("assignment record exceeds the size limit")
	}
	return planfile.Create(dir, RecordName, rec)
}
