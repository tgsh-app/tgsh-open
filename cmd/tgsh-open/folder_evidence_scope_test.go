package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	f "github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

// Two readers of a stored scan must distinguish an unrelated gap from a
// missing explicit key. A previous listing cannot fill the latter gap.
func TestFolderEvidenceObservationBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observations.sqlite")
	user := inventory.Key{PeerType: "user", PeerID: "7"}
	channel := inventory.Key{PeerType: "channel", PeerID: "7"}
	first := time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC)
	save := func(at time.Time, includeUser bool, count *int, mention *bool) {
		t.Helper()
		scan := &f.DialogScan{Main: f.ScanStatus{Status: inventory.Complete}, Archive: f.ScanStatus{Status: inventory.Partial, Reason: inventory.ReadError}}
		dialogs := map[inventory.Key]f.Dialog{
			channel: {Member: f.Member{Key: channel, Kind: "channel"}, Category: f.Broadcast, Mention: mention,
				Facts: f.Fact{ListedAt: at, ObservedAt: at, Category: new("broadcast"), UnreadCount: count, Mention: mention}},
		}
		if includeUser {
			dialogs[user] = f.Dialog{Member: f.Member{Key: user, Kind: "user"}, Category: f.Contact,
				Facts: f.Fact{ListedAt: at, ObservedAt: at, Category: new("contact")}}
		}
		folders := []f.Folder{
			{ID: 2, Kind: "ordinary", Rules: f.Rules{Pinned: []f.RulePeer{{Key: channel}}, Include: []f.RulePeer{{Key: user}}}},
			{ID: 3, Kind: "ordinary", Rules: f.Rules{Broadcasts: true, ExcludeRead: true}},
			{ID: 4, Kind: "ordinary", Rules: f.Rules{Pinned: []f.RulePeer{{Key: user}, {Key: channel}}, Exclude: []f.RulePeer{{Key: channel}}}},
		}
		s := f.Evaluate(folders, scan, dialogs, at)
		s.Evidence = f.RetainEvidence("101", at.Add(-time.Second), at.Add(-time.Millisecond), s, dialogs)
		if _, err := inventorydb.SaveFolders(t.Context(), path, "demo", "101", s); err != nil {
			t.Fatal(err)
		}
	}
	save(first, true, new(0), nil)
	second := first.Add(7 * time.Second)
	save(second, false, nil, new(true))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read := func(dest any, args ...string) {
		t.Helper()
		var out, diag bytes.Buffer
		code, err := run(t.Context(), append(args, "--db", path, "--profile", "demo", "--format-version", "2"), &out, &diag)
		if err != nil || code != 0 || diag.Len() != 0 {
			t.Fatalf("%v: %d %v %s", args, code, err, diag.String())
		}
		if err := json.Unmarshal(out.Bytes(), dest); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []time.Time{second, first, second} {
		stamp := at.Format(time.RFC3339)
		var overview inventorydb.OverviewV2
		read(&overview, "db", "overview", "--output", "full", "--as-of", stamp)
		doc := overview.Evidence
		if doc.Scope != "partial" || doc.OwnerUserID != "101" || doc.ScopeAt == nil || *doc.ScopeAt != stamp || len(doc.Folders) != 3 {
			t.Fatalf("scope: %+v", doc)
		}
		for _, folder := range doc.Folders {
			var explain f.EvidenceExplanation
			read(&explain, "folders", "explain", "--at", stamp, "--folder", strconv.Itoa(folder.FolderID))
			if explain.ObservedAt != stamp || !reflect.DeepEqual(explain.Evidence, doc) {
				t.Fatalf("different observations for %v", stamp)
			}
			details := map[string]f.EvidenceDetail{}
			for _, d := range explain.Details {
				details[d.Key] = d
			}
			u, c := details["user/7"], details["channel/7"]
			switch folder.FolderID {
			case 2:
				if c.Outcome != "member" || !slices.Contains(c.Reasons, "pinned") {
					t.Fatalf("pin: %+v", c)
				}
				if at == first {
					if !folder.Complete || u.Outcome != "member" || len(folder.Members) != 2 {
						t.Fatalf("static list: %+v", folder)
					}
				} else if folder.Complete || len(folder.Members) != 1 || u.Listing != "unobserved" || u.Fact != nil || u.Outcome != "unknown" || !slices.Contains(u.Reasons, "explicit_outside_scope") || !slices.Contains(folder.Reasons, "unresolved_reference") {
					t.Fatalf("historical inclusion leaked: %+v %+v", folder, u)
				}
			case 3:
				if folder.Complete || !slices.Contains(folder.Reasons, "scope_partial") || c.Fact == nil {
					t.Fatalf("dynamic: %+v", folder)
				}
				if at == first {
					if c.Outcome != "unknown" || c.Fact.UnreadCount == nil || *c.Fact.UnreadCount != 0 {
						t.Fatalf("zero without mark or mentions: %+v", c)
					}
				} else if c.Outcome != "member" || c.Fact.UnreadCount != nil || !slices.Contains(c.Reasons, "mention") {
					t.Fatalf("mention: %+v", c)
				}
			case 4:
				if !slices.Equal(explain.Rules.Pinned, []string{"user/7", "channel/7"}) || c.Outcome != "excluded" || !slices.Contains(c.Reasons, "conflict") || folder.Complete {
					t.Fatalf("pin conflict: %+v %+v", c, folder)
				}
			default:
				t.Fatalf("unexpected folder %d", folder.FolderID)
			}
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("offline commands modified stored observations")
	}
}
