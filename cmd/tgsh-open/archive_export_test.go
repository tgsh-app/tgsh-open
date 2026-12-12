package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestArchiveExportOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	sourceDir := filepath.Join(dir, "sources")
	if err := os.Mkdir(sourceDir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"desktop.txt": "desktop bytes\n",
		"gotd.txt":    "gotd bytes\n",
		"desktop.json": `{"type":"public_channel","id":725,"name":"Example","messages":[
			{"id":42,"type":"message","date_unixtime":"18000","text":"Desktop observation","file":"desktop.txt"},
			{"id":43,"type":"message","date_unixtime":"18001","text":"Missing file","file":"missing.txt"}
		]}`,
		"gotd.json": `{"channel_id":725,"channel":"example","messages":[
			{"id":40,"date":17999,"text":"Before window"},
			{"id":42,"date":18002,"text":"Gotd observation","media":"document","file":"gotd.txt"},
			{"id":45,"date":104400,"text":"In unknown day"}
		]}`,
		"edit.json": `{"channel_id":725,"channel":"example","messages":[
			{"id":42,"date":18003,"text":"Gotd revision","media":"document"}
		]}`,
		"outside.json": `{"channel_id":725,"channel":"example","messages":[
			{"id":42,"date":190800,"text":"At exclusive end"}
		]}`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(sourceDir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	command := func(wantOK bool, args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		cli := append([]string{"archive", args[0], "--db", path}, args[1:]...)
		code, err := run(t.Context(), cli, &out, &diagnostics)
		if wantOK && (code != 0 || err != nil || diagnostics.Len() != 0) ||
			!wantOK && (code != 1 || err == nil || out.Len() != 0) {
			t.Fatalf("archive %q = (%d, %v), output %q, diagnostics %q", args, code, err, out.String(), diagnostics.String())
		}
		return out.Bytes()
	}
	command(true, "import", "--source", "desktop", "--account", "example", "--confirm-complete",
		"--from", "1970-01-01", "--to", "1970-01-01", "--timezone", "America/New_York", filepath.Join(sourceDir, "desktop.json"))
	for _, name := range []string{"gotd.json", "edit.json", "outside.json"} {
		command(true, "import", "--source", "gotd", filepath.Join(sourceDir, name))
	}
	if err := os.RemoveAll(sourceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	window := []string{"--channel", "725", "--from", "1970-01-01", "--to", "1970-01-02", "--timezone", "America/New_York"}
	args := append([]string{"export"}, window...)
	first, second := command(true, args...), command(true, args...)
	if !bytes.Equal(first, second) {
		t.Fatalf("repeated exports differ: %s vs %s", first, second)
	}
	var exported archivedb.ArchiveExport
	if err := json.Unmarshal(first, &exported); err != nil || exported.Format != "tgsh-open.archive-export" ||
		exported.Version != 1 || exported.ChannelID != "725" || len(exported.ChannelSources) != 2 || len(exported.Observations) != 5 {
		t.Fatalf("archive export = %s, %v", first, err)
	}
	observations := exported.Observations
	if observations[0].Source != "gotd" || observations[1].Source != "gotd" || observations[0].Digest >= observations[1].Digest ||
		observations[2].Source != "desktop" || observations[2].MessageID != "42" || observations[3].MessageID != "43" ||
		observations[4].MessageID != "45" || observations[2].Date != 18000 || observations[4].Date != 104400 {
		t.Fatalf("unexpected observation order or filtering: %s", first)
	}
	var coverage archivedb.CoverageReport
	if err := json.Unmarshal(command(true, append([]string{"coverage"}, window...)...), &coverage); err != nil ||
		!reflect.DeepEqual(exported.Coverage, coverage) || len(coverage.Days) != 2 || len(coverage.Scopes) != 1 ||
		coverage.Days[0].Status != "confirmed" || coverage.Days[1].Status != "need_check" {
		t.Fatalf("export coverage = %+v, standalone coverage = %+v, %v", exported.Coverage, coverage, err)
	}
	scope := coverage.Scopes[0]
	if len(scope.ConfirmedIntervals) != 1 || len(scope.Gaps) != 1 || scope.ConfirmedIntervals[0].Start != 18000 ||
		scope.ConfirmedIntervals[0].End != 104400 || scope.Gaps[0].Start != 104400 || scope.Gaps[0].End != 190800 {
		t.Fatalf("unexpected confirmed intervals and gaps: %+v", scope)
	}
	for _, o := range observations {
		key := fmt.Sprintf("channel:725:%s:%s:%s", o.MessageID, o.Source, o.Digest)
		if o.Key != key || o.SourceType != "channel" || o.ChannelID != "725" || len(o.Digest) != 64 {
			t.Fatalf("unexpected observation identity: %+v", o)
		}
		var original archivedb.ContextResult
		out := command(true, "context", "--observation", key, "--before", "0", "--after", "0")
		if err := json.Unmarshal(out, &original); err != nil || original.ChannelID != 725 ||
			fmt.Sprint(original.Target.ID) != o.MessageID || original.Target.Text != o.Text ||
			!reflect.DeepEqual(original.Target.Observations, []archivedb.Observation{o.Observation}) {
			t.Fatalf("context for %s = %s, %v", key, out, err)
		}
		if o.Attachment == nil {
			if o.Text != "In unknown day" {
				t.Fatalf("missing attachment metadata: %+v", o)
			}
			command(false, "extract", "--observation", key)
			continue
		}
		switch o.Text {
		case "Desktop observation", "Gotd observation":
			payload := command(true, "extract", "--observation", key)
			if o.Attachment.Status != "stored" || string(payload) != files[o.Source+".txt"] ||
				o.Attachment.SHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
				t.Fatalf("wrong attachment for %s: %+v, %q", key, o.Attachment, payload)
			}
		case "Missing file", "Gotd revision":
			wantStatus := "missing"
			if o.Text == "Gotd revision" {
				wantStatus = "omitted"
			}
			if o.Attachment.Status != wantStatus || o.Attachment.SHA256 != "" {
				t.Fatalf("wrong attachment for %s: %+v", key, o.Attachment)
			}
			command(false, "extract", "--observation", key)
		default:
			t.Fatalf("unexpected observation: %+v", o)
		}
	}
	wrongSource := strings.Replace(observations[2].Key, ":desktop:", ":gotd:", 1)
	command(false, "context", "--observation", wrongSource)
	command(false, "extract", "--observation", wrongSource)
	command(false, "context", "--observation", observations[2].Key, "--channel", "725")
	command(false, "extract", "--observation", "")
	command(false, "export", "--channel", "725", "--from", "1970-01-01", "--to", "1970-01-02")
	if out := command(true, "extract", "--channel", "725", "--message", "42"); string(out) != files["gotd.txt"] {
		t.Fatalf("preferred extract = %q", out)
	}
	jan3 := command(true, "export", "--channel", "725", "--from", "1970-01-03", "--to", "1970-01-03", "--timezone", "America/New_York")
	var nextDay archivedb.ArchiveExport
	if err := json.Unmarshal(jan3, &nextDay); err != nil || len(nextDay.Observations) != 1 ||
		nextDay.Observations[0].Text != "At exclusive end" || nextDay.Observations[0].Date != 190800 {
		t.Fatalf("January 3 export = %s, %v", jan3, err)
	}
	empty := command(true, "export", "--channel", "725", "--from", "1970-01-04", "--to", "1970-01-04", "--timezone", "America/New_York")
	var emptyExport archivedb.ArchiveExport
	if err := json.Unmarshal(empty, &emptyExport); err != nil || emptyExport.Observations == nil || len(emptyExport.Observations) != 0 {
		t.Fatalf("empty export = %s, %v", empty, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline reads changed archive bytes: %v", err)
	}
}
