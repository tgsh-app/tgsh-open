package archivefetch

import (
	"io"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestArchivePlanMatchesUpdateAndSingleSourceFolder(t *testing.T) {
	opts := newFolderTestOptions(t)
	opts.Plan = true
	opts.From, opts.To, opts.Timezone = "2026-04-05", "2026-04-16", "Asia/Novosibirsk"
	opts.clock = func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	saveFolderTestSnapshot(t, opts, 1, true, folderTestChannel(725, "sample"))
	scope := opts.coverage(725, folderOwner)
	seed := scope
	seed.From, seed.To = "2026-04-10", "2026-04-15"
	seedEmptyFetch(t, opts.DB, seed)
	for _, complete := range []bool{false, true} {
		if complete {
			seedEmptyFetch(t, opts.DB, scope)
		}
		coverage, err := archivedb.UpdateCoverage(t.Context(), opts.DB, scope)
		if err != nil {
			t.Fatal(err)
		}
		update := planUpdate(scope, coverage.Days, opts.now())
		folder, err := updateFolder(t.Context(), opts, func(Options, io.Writer) runSession {
			t.Fatal("opened session")
			return nil
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		p := archivedb.PlanHistory(t.Context(), opts.DB, archivedb.PlanOptions{CoverageOptions: scope, AsOf: opts.now(), Mode: "strict"})
		if p.Details == nil || (p.Decision == "satisfied") != complete || (p.History == "complete") != complete ||
			(folder.Summary.Status == "complete") != complete || len(folder.Results) != 1 ||
			len(p.Gaps) != len(coverage.Scopes[0].Gaps) || len(p.Covered) != 1 ||
			len(p.Evidence) == 0 || p.Evidence[0].Quality != "empty" {
			t.Fatalf("plan %+v folder %+v", p, folder.Summary)
		}
		var planned, pending, reads []string
		for _, w := range update.Planned {
			planned = append(planned, w.From)
		}
		for j, day := range folder.Results[0].Coverage.Days {
			if day.Status == "pending" {
				pending = append(pending, day.Date)
			}
			for _, a := range p.Actions {
				if a.Kind != "read" {
					t.Fatalf("unexpected action %+v", a)
				}
				for _, w := range a.Windows {
					if w.Start.Unix() < coverage.Days[j].End && w.End.Unix() > coverage.Days[j].Start {
						reads = append(reads, day.Date)
					}
				}
			}
		}
		if !slices.Equal(planned, reads) || !slices.Equal(pending, reads) || !complete && len(reads) != 6 {
			t.Fatalf("update %v folder %v plan %v", planned, pending, reads)
		}
	}
}
