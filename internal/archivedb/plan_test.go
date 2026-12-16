package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func historyOptions() PlanOptions {
	return PlanOptions{CoverageOptions: CoverageOptions{ChannelID: 725, CoverageScope: CoverageScope{Account: "demo", OwnerID: 101},
		Window: Window{From: "2026-01-01", To: "2026-01-01", Timezone: "Asia/Novosibirsk"}},
		AsOf: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), Mode: "repeat"}
}

func TestArchivePlanImports(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := writeFixture(t, filepath.Join(dir, "input.json"), `{"name":"PRIVATE","type":"public_channel","id":725,"messages":[
		{"id":42,"type":"message","date_unixtime":"1767225601","text":"BODY","file":"missing.bin"}]}`)
	opts := historyOptions()
	for _, imp := range []ImportOptions{
		{Account: "other", Window: opts.Window, ConfirmComplete: true},
		{},
		{Account: opts.Account, Window: opts.Window},
		{Account: opts.Account, Window: opts.Window, ConfirmComplete: true},
	} {
		if _, err := ImportWithOptions(t.Context(), path, desktop, input, imp); err != nil {
			t.Fatal(err)
		}
		p := PlanHistory(t.Context(), path, opts)
		claim := imp.Account == opts.Account && imp.ConfirmComplete
		if p.Details == nil || p.History != "unknown" || len(p.Covered) != 0 || len(p.Gaps) != 1 || p.PriorEquivalent ||
			len(p.Evidence) != 0 || slices.Contains(p.Reasons, "unresolved") != (imp.Account != "other") ||
			slices.Contains(p.Reasons, "unproven") != claim || claim && p.Decision != "verify" || !claim && p.Decision != "work" {
			t.Fatalf("import %+v: %s %+v", imp, p.Decision, p.Details)
		}
		files := opts
		files.Types = []string{"document"}
		withFiles := PlanHistory(t.Context(), path, files)
		if withFiles.Decision != p.Decision || withFiles.PriorEquivalent || len(withFiles.Files) != 1 ||
			withFiles.Files[0] != (archiveplan.FileSummary{Type: "document"}) || !slices.Contains(withFiles.Reasons, "incomplete_catalog") {
			t.Fatalf("ownerless import %+v: %s %+v", imp, withFiles.Decision, withFiles.Details)
		}
	}
}

func TestArchivePlanExactScopeAndAttemptStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	opts := historyOptions()
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	started := b.End - 60
	err = importTransaction(t.Context(), path, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO channels VALUES (725), (-725), (726)"); err != nil {
			return err
		}
		for j, change := range []func(*CoverageObservation){
			func(o *CoverageObservation) { o.ChannelID = -725 },
			func(o *CoverageObservation) { o.ChannelID = 726 },
			func(o *CoverageObservation) { o.OwnerID = 102 },
			func(o *CoverageObservation) { o.Account = "other" },
			func(o *CoverageObservation) { o.StartedAt = started },
			func(o *CoverageObservation) { o.Outcome = "failed" },
			func(o *CoverageObservation) { o.Outcome = "running"; o.FinishedAt = 0 },
			func(o *CoverageObservation) { o.Outcome = "saved" },
			func(o *CoverageObservation) { o.StartedAt = opts.AsOf.Unix() + 1; o.FinishedAt = o.StartedAt + 1 },
		} {
			o := CoverageObservation{ID: fmt.Sprintf("PRIVATE-%d", j), ChannelID: 725, Source: gotd, CoverageScope: opts.CoverageScope,
				Origin: "live", RangeOrigin: "request", Window: opts.Window, Interval: &b, StartedAt: b.End, FinishedAt: b.End + 1, Outcome: "complete"}
			change(&o)
			if err := writeCoverage(t.Context(), tx, o); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := PlanHistory(t.Context(), path, opts)
	if p.Decision != "verify" || p.History != "partial" || len(p.Evidence) != 4 || len(p.Covered) != 1 ||
		p.Covered[0].End.Unix() != started || len(p.Gaps) != 1 || p.Gaps[0].Start.Unix() != started ||
		p.Gaps[0].End.Unix() != b.End || p.PriorEquivalent {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	for _, e := range p.Evidence {
		if e.Imported || e.Method != "history" {
			t.Fatal(e)
		}
	}
	raw, err := json.Marshal(p)
	if err != nil || bytes.Contains(raw, []byte("PRIVATE")) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestArchivePlanLegacyAndAccess(t *testing.T) {
	opts := historyOptions()
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.sqlite")
	opts.Types = []string{"document"}
	opts.LocalForbidden = true
	if p := PlanHistory(t.Context(), path, opts); p.Reason != "forbidden" || p.Details != nil {
		t.Fatal(p)
	}
	opts.LocalForbidden = false
	if p := PlanHistory(t.Context(), dir, opts); p != archiveplan.Refuse("unavailable_store") {
		t.Fatal(p)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(legacySchema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 1;", applicationID) + `
		INSERT INTO channels VALUES (725);
		INSERT INTO channel_sources VALUES (725,'gotd','PRIVATE','2026-01-01','2026-01-01','UTC');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	opts.ExecutionForbidden = true
	p := PlanHistory(t.Context(), path, opts)
	if p.Decision != "blocked" || p.History != "unknown" || !slices.Contains(p.Reasons, "unresolved") ||
		!slices.Contains(p.Reasons, "forbidden") || len(p.Actions) != 0 || len(p.Gaps) != 1 ||
		len(p.Files) != 1 || p.Files[0].ExpectedKnown {
		t.Fatal(p)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("changed legacy database")
	}
	before[18], before[19] = 2, 2
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if p := PlanHistory(t.Context(), path, opts); p != archiveplan.Refuse("unavailable_store") {
		t.Fatal(p)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("side files %v, %v", entries, err)
	}
}
