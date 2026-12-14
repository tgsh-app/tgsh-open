package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestFoldersDiffCLI(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	a := folderinventory.Snapshot{ObservedAt: time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC), Complete: true,
		Folders: []folderinventory.Folder{{ID: 2, Title: "Example", Kind: "shared", Status: inventory.Complete, Members: []folderinventory.Member{}}}}
	b := a
	b.ObservedAt = a.ObservedAt.Add(time.Nanosecond)
	b.Complete = false
	b.Folders = []folderinventory.Folder{}
	for _, s := range []folderinventory.Snapshot{a, b} {
		if _, err := inventorydb.SaveFolders(ctx, path, "example", "101", s); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_PROXY", "invalid")
	collectorCalled := false
	collect := func(context.Context, collector.Options, io.Writer) (string, *folderinventory.Snapshot, error) {
		collectorCalled = true
		return "", nil, errors.New("unexpected live collector")
	}
	base := []string{"diff", "--db", path, "--profile", "example"}
	first := a.ObservedAt.In(time.FixedZone("example", 3600)).Format(time.RFC3339Nano)
	second := b.ObservedAt.Format(time.RFC3339Nano)
	for _, times := range [][2]string{{first, second}, {first, first}, {second, first}} {
		args := append(append([]string{}, base...), "--from", times[0], "--to", times[1])
		var out, diagnostics bytes.Buffer
		code, err := runFoldersWithCollector(ctx, args, &out, &diagnostics, collect)
		var got inventorydb.FolderDifference
		if code != 0 || err != nil || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), &got) != nil || got.OwnerUserID != "101" || got.Profile != "example" {
			t.Fatalf("diff = %d, %v, %s; %s", code, err, &out, &diagnostics)
		}
		for _, d := range got.Definitions {
			if len(d.Changes) != 0 {
				t.Fatalf("partial folder list implied appearance/disappearance: %+v", d)
			}
		}
	}
	for _, flags := range [][]string{
		{}, {"--from", first}, {"--to", second},
		{"--from", "", "--to", second}, {"--from", "invalid", "--to", second},
		{"--from", first, "--to", "0001-01-01T00:00:00Z"},
		{"--from", "2026-12-01T10:00:00.0000001239Z", "--to", second},
		{"--from", first, "--to", "2026-12-01T10:00:00.0000001249Z"},
		{"--from", first, "--to", b.ObservedAt.Add(time.Nanosecond).Format(time.RFC3339Nano)},
		{"--from", first, "--to", second, "extra"},
		{"--from", first, "--to", second, "--first", "example-other"},
		{"--from", first, "--to", second, "--at", first},
	} {
		var out, diagnostics bytes.Buffer
		code, err := runFoldersWithCollector(ctx, append(append([]string{}, base...), flags...), &out, &diagnostics, collect)
		if code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("invalid flags %q = %d, %v, %s", flags, code, err, &out)
		}
	}
	for _, args := range [][]string{{"folders", "diff", "--help"}, {"help", "folders", "diff"}, {"folders", "--help"}, {"help"}} {
		var out, diagnostics bytes.Buffer
		if code, err := run(ctx, args, &out, &diagnostics); code != 0 || err != nil || !strings.Contains(out.String(), "folders diff") {
			t.Fatalf("help %q = %d, %v, %s", args, code, err, &out)
		}
	}
	if collectorCalled {
		t.Fatal("offline diff invoked collector")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline diff changed bytes: %v", err)
	}
}
