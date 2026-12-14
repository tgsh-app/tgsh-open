package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestInventorySummaryCLI(t *testing.T) {
	// These settings are unusable for Telegram and must not affect local reads.
	t.Setenv("TG_PROXY", "invalid://synthetic-secret")
	t.Setenv("APP_ID", "invalid")
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	fixtures := "../../docs/contracts/inventory-v1/examples"
	for _, spec := range []struct{ profile, owner, file string }{
		{"private-label-a", "101", "a-complete.json"},
		{"private-label-b", "202", "b-complete.json"},
		{"private-label-a", "", "a-partial.json"},
	} {
		if _, err := inventorydb.Import(t.Context(), path, spec.profile, spec.owner, filepath.Join(fixtures, spec.file)); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"db", "compare", "--db", path, "--first", "private-label-a", "--second", "private-label-b"}
	var baseline, diagnostics bytes.Buffer
	if code, err := run(t.Context(), args, &baseline, &diagnostics); code != 0 || err != nil {
		t.Fatalf("default compare: %d, %v", code, err)
	}
	var ordinary inventorydb.ProfileComparison
	if err := json.Unmarshal(baseline.Bytes(), &ordinary); err != nil || !ordinary.First.Complete {
		t.Fatalf("default comparison changed: %+v, %v", ordinary, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var first bytes.Buffer
	for i := 0; i < 2; i++ {
		var out bytes.Buffer
		diagnostics.Reset()
		code, err := run(t.Context(), append(append([]string{}, args...), "--summary"), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("summary: %d, %v, %q", code, err, diagnostics.String())
		}
		var got inventorydb.ComparisonSummary
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Version != 1 || got.First.LastAttempt.Complete {
			t.Fatalf("summary JSON = %q, %v", out.String(), err)
		}
		for _, forbidden := range []string{"private-label", path, "Заметки", "title", "username", "text", "profile"} {
			if strings.Contains(out.String(), forbidden) {
				t.Fatalf("summary disclosed %q", forbidden)
			}
		}
		if i == 0 {
			first.Write(out.Bytes())
		} else if !bytes.Equal(first.Bytes(), out.Bytes()) {
			t.Fatal("repeated offline output differs")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("summary changed database bytes")
	}
	var disabled bytes.Buffer
	if code, err := run(t.Context(), append(append([]string{}, args...), "--summary=false"), &disabled, &diagnostics); code != 0 || err != nil || !bytes.Equal(baseline.Bytes(), disabled.Bytes()) {
		t.Fatalf("disabled summary changed default: %d, %v", code, err)
	}
}

func TestInventorySummaryCLIFailures(t *testing.T) {
	for _, args := range [][]string{
		{"--summary", "--db", "/synthetic-private/missing.sqlite", "--first", "private-a", "--second", "private-b"},
		{"--summary=private-invalid"},
		{"--unknown=private-invalid", "--summary"},
		{"--summary", "private-positional"},
		{"--summary", "--first-at", "private-invalid"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"db", "compare"}, args...), &out, &diagnostics)
		if code != 1 || err == nil || err.Error() != "inventory summary request failed; check flags and local source" ||
			out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("summary failure: %d, %v, stdout=%q diagnostics=%q", code, err, out.String(), diagnostics.String())
		}
	}
	for _, args := range [][]string{{"--db", "--summary"}, {"--first=--summary"}, {"--", "--summary"}} {
		if inventorySummaryRequested(args) {
			t.Fatalf("value treated as flag: %q", args)
		}
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"db", "compare", "--summary", "--help"}, &out, &diagnostics)
	if code != 0 || err != nil || !strings.Contains(out.String(), "--summary") {
		t.Fatalf("summary help: %d, %v, %q", code, err, out.String())
	}
}

type inventorySummaryFailWriter struct{}

func (inventorySummaryFailWriter) Write([]byte) (int, error) {
	return 0, errors.New("synthetic private writer failure")
}

func TestInventorySummaryWriterFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	if _, err := inventorydb.Import(t.Context(), path, "A", "101", "../../docs/contracts/inventory-v1/examples/a-complete.json"); err != nil {
		t.Fatal(err)
	}
	code, err := run(t.Context(), []string{"db", "compare", "--db", path, "--first", "A", "--second", "A", "--summary"}, inventorySummaryFailWriter{}, &bytes.Buffer{})
	if code != 1 || err == nil || err.Error() != "inventory summary request failed; check flags and local source" {
		t.Fatalf("writer failure: %d, %v", code, err)
	}
}
