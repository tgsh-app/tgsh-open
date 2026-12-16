package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func planSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	data, err := os.ReadFile("../../docs/contracts/archive-plan-v1/plan.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	const url = "urn:archive-plan:1"
	if err := compiler.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestArchivePlanCLI(t *testing.T) {
	schema := planSchema(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "PRIVATE.sqlite")
	base := []string{"archive", "plan", "--db", path, "--account", "demo", "--owner", "9007199254740995",
		"--from", "2026-01-01", "--to", "2026-01-01", "--timezone", "UTC", "--as-of", "2026-05-01T00:00:00Z"}
	target := []string{"--peer-type", "channel", "--peer-id", "9007199254740993"}
	check := func(reason string, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		code, err := run(t.Context(), append(base, args...), &out, &diag)
		if err != nil || diag.Len() != 0 || strings.Contains(out.String(), "PRIVATE") || code != 0 && reason == "" || code != 1 && reason != "" {
			t.Fatalf("exit %d %v %s %s", code, err, &out, &diag)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(out.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		if err = schema.Validate(doc); err != nil {
			t.Fatalf("%v\n%s", err, &out)
		}
		var p archiveplan.Plan
		if err = json.Unmarshal(out.Bytes(), &p); err != nil || p.Reason != reason {
			t.Fatalf("%v %s", err, &out)
		}
		if reason == "" && (p.Decision != "work" || p.History != "unknown" || p.Request.Scope.Owner != "9007199254740995" ||
			p.Request.Scope.PeerID != "9007199254740993" || len(p.Request.Types) != 0 || len(p.Gaps) != 1) {
			t.Fatal(&out)
		}
		return out.String()
	}
	check("unavailable_store", target...)
	check("wrong_owner", append(target, "--expect-owner", "102")...)
	check("unresolved", append(target, "--peer-id", "725")...)
	check("unresolved", append(target, "--execution-forbidden", "--execution-forbidden=false")...)
	check("invalid_input", append(target, "--feed", "other")...)
	check("wrong_owner", append(target, "--types", "photo", "--expect-owner", "102")...)
	check("unresolved", append(target, "--types", "photo", "--types", "document")...)
	for _, bad := range []string{"", "photo,", "photo,photo", "audio", "PRIVATE"} {
		check("invalid_input", append(target, "--types", bad)...)
	}
	for _, args := range [][]string{{"--channel", "@PRIVATE"}, {"--session-profile", "PRIVATE"}, {"--peer-type", "chat", "--peer-id", "725"},
		{"--peer-type", "channel", "--peer-id", "0725"}, {"--peer-type", "channel", "--peer-id", "9223372036854775808"},
		{"--peer-type", "channel", "--peer-id", "-725"}, {"--peer-type", "channel", "--peer-id", "725", "--mode", "bad"}} {
		check("invalid_input", args...)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("created files on refusal")
	}
	input := filepath.Join(dir, "export.json")
	if err := os.WriteFile(input, []byte(`{"channel":"PRIVATE","channel_id":9007199254740993,"messages":[{"id":1,"date":1767225601,"text":"PRIVATE"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := archivedb.Import(t.Context(), path, "gotd", input); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if check("", target...) != check("", target...) {
		t.Fatal("non-deterministic plan")
	}
	var out, diag bytes.Buffer
	code, err := run(t.Context(), append(append(base, target...), "--output", "text"), &out, &diag)
	if code != 0 || err != nil || !strings.Contains(out.String(), "history unknown") || !strings.Contains(out.String(), "read [2026-01-01T00:00:00Z, 2026-01-02T00:00:00Z)") {
		t.Fatal(&out, err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("changed database")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatal("created side files")
	}
}

func TestArchivePlanFilesCLI(t *testing.T) {
	schema := planSchema(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "PRIVATE.sqlite")
	input := filepath.Join(dir, "input.json")
	scope := archivedb.CoverageOptions{ChannelID: 9007199254740993, CoverageScope: archivedb.CoverageScope{OwnerID: 9007199254740995, Account: "demo"},
		Window: archivedb.Window{From: "2020-01-01", To: "2020-01-01", Timezone: "UTC"}}
	attempt, err := archivedb.BeginFetchAt(t.Context(), path, scope, time.Unix(1578000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	history, err := attempt.ChannelHistory(scope.ChannelID, 1577836800, 1577923200, func() time.Time { return time.Unix(1578000001, 0) })
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len("PRIVATE"))
	photo := archivedb.Observation{Date: 1577836801, Text: "PRIVATE", Media: "photo", Attachment: &archivedb.Attachment{Kind: "photo", MediaID: "9007199254740998", Rendition: "y", Size: &size}}
	if err := history.Observe(t.Context(), 12346, 0, photo); err != nil {
		t.Fatal(err)
	}
	history.Downloaded(12346, fmt.Sprintf("%x", sha256.Sum256([]byte("PRIVATE"))))
	doc := archivedb.Observation{Date: 1577836800, Text: "PRIVATE", Media: "document", Attachment: &archivedb.Attachment{Kind: "document", OriginalName: "PRIVATE", MediaID: "9007199254740997", Status: "missing"}}
	if err := history.Observe(t.Context(), 12345, 0, doc); err != nil {
		t.Fatal(err)
	}
	rawInput := []byte(`{"channel":"PRIVATE","channel_id":9007199254740993,"from":"2020-01-01","to":"2020-01-01","timezone":"UTC","messages":[
		{"id":12346,"date":1577836801,"text":"PRIVATE","media":"photo","file":"PRIVATE.jpg","size":7,"media_id":"9007199254740998","rendition":"y"},
		{"id":12345,"date":1577836800,"text":"PRIVATE","media":"document","original_name":"PRIVATE","media_id":"9007199254740997","file_status":"missing"}]}`)
	if err := os.WriteFile(input, rawInput, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PRIVATE.jpg"), []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Publish(t.Context(), input, fmt.Sprintf("%x", sha256.Sum256(rawInput))); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"archive", "plan", "--db", path, "--account", "demo", "--owner", "9007199254740995", "--peer-type", "channel", "--peer-id", "9007199254740993",
		"--from", scope.From, "--to", scope.To, "--timezone", "UTC", "--as-of", "2099-01-01T00:00:00Z", "--mode", "repeat", "--types", "photo,document"}
	call := func(args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		code, err := run(t.Context(), append(base, args...), &out, &diag)
		if code != 0 || err != nil || diag.Len() != 0 || strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), "9007199254740997") {
			t.Fatalf("%d %v %s %s", code, err, &out, &diag)
		}
		return out.String()
	}
	read := func(s string) archiveplan.Plan {
		t.Helper()
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(s))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatal(err, s)
		}
		var p archiveplan.Plan
		if err := json.Unmarshal([]byte(s), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	raw := call()
	p := read(raw)
	if raw != call() || p.History != "unknown" || p.Decision != "work" || p.PriorEquivalent || !slices.Equal(p.Request.Types, []string{"photo", "document"}) ||
		len(p.Files) != 2 || p.Files[0].Verified != 1 || p.Files[1].Missing != 1 || !p.Files[0].ExpectedKnown || !p.Files[1].ExpectedKnown ||
		len(p.Actions) != 2 || p.Actions[0].Kind != "verify" || p.Actions[1].Kind != "fetch" || len(p.Actions[1].Files) != 1 || len(p.Actions[1].Windows) != 0 {
		t.Fatal(raw)
	}
	report := call("--output", "text")
	for _, part := range []string{"photo  expected_known true  verified 1", "document  expected_known true  verified 0  missing 1", "fetch file " + p.Actions[1].Files[0]} {
		if !strings.Contains(report, part) {
			t.Fatal(report)
		}
	}
	if p := read(call("--execution-forbidden")); p.Decision != "blocked" || len(p.Actions) != 0 || p.Files[1].Missing != 1 {
		t.Fatal(p)
	}
	base[len(base)-1] = "video"
	if p := read(call()); !slices.Contains(p.Reasons, "unsupported") || len(p.Files) != 1 || p.Files[0].Type != "video" || !strings.Contains(call("--output", "text"), "Video is unsupported") {
		t.Fatal(p)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("plan changed the archive")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 3 {
		t.Fatalf("side files %v %v", entries, err)
	}
}

func TestArchivePlanC2Refusals(t *testing.T) {
	var vectors struct {
		Scope    archiveplan.Scope
		Defaults archiveplan.Request
		Cases    []struct {
			ID     string
			Input  struct{ Access string }
			Expect struct{ Decision, Reason string }
		}
	}
	raw, err := os.ReadFile("../../docs/contracts/archive-plan-v1/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, s := vectors.Defaults, vectors.Scope
	for _, tc := range vectors.Cases {
		if tc.Expect.Decision != "refused" {
			continue
		}
		t.Run(tc.ID, func(t *testing.T) {
			path := filepath.Join(dir, "missing.sqlite")
			args := []string{"archive", "plan", "--account", s.Account, "--owner", s.Owner, "--peer-type", s.PeerType, "--peer-id", s.PeerID,
				"--from", r.First, "--to", r.Last, "--timezone", r.Timezone, "--as-of", r.AsOf.Format(time.RFC3339), "--types", strings.Join(r.Types, ",")}
			switch tc.Input.Access {
			case "deny_local":
				p := archivedb.PlanHistory(t.Context(), path, archivedb.PlanOptions{LocalForbidden: true, Types: r.Types})
				if p != archiveplan.Refuse(tc.Expect.Reason) {
					t.Fatal(p)
				}
				return
			case "missing_db":
			case "inaccessible_db":
				path = dir
			case "wrong_owner":
				args = append(args, "--expect-owner", "102")
			case "ambiguous":
				args = append(args, "--peer-id", "726")
			default:
				t.Fatal(tc.Input.Access)
			}
			var out, diag bytes.Buffer
			code, err := run(t.Context(), append(args, "--db", path), &out, &diag)
			var p archiveplan.Plan
			if code != 1 || err != nil || diag.Len() != 0 || json.Unmarshal(out.Bytes(), &p) != nil || p != archiveplan.Refuse(tc.Expect.Reason) {
				t.Fatalf("%d %v %s %s", code, err, &out, &diag)
			}
		})
	}
}
