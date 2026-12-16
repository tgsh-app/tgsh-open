package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func TestArchivePlanCLI(t *testing.T) {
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
