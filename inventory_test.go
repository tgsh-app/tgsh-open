package inventory

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const examples = "docs/contracts/inventory-v1/examples"

func fixture(t *testing.T, name string) *Observation {
	t.Helper()
	o, err := ReadFile(filepath.Join(examples, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestFixtureCompareAndSearch(t *testing.T) {
	a := fixture(t, "a-complete")
	b := fixture(t, "b-complete")
	partial := fixture(t, "a-partial")
	report, err := Compare(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if !report.First.Complete || !report.Second.Complete ||
		report.First.OwnerUserID != "101" || report.Second.OwnerUserID != "202" ||
		!reflect.DeepEqual(report.Common, []Key{{"channel", "1000123456"}}) ||
		!reflect.DeepEqual(report.OnlyFirst, []Key{{"chat", "733"}, {"user", "800"}}) ||
		!reflect.DeepEqual(report.OnlySecond, []Key{{"chat", "744"}, {"user", "733"}}) {
		t.Fatalf("unexpected comparison: %+v", report)
	}
	for _, test := range []struct {
		o         *Observation
		title, id string
		want      Key
		folder    string
	}{
		{a, "кЛу", "", Key{"chat", "733"}, "main"},
		{b, "КЛУБ", "", Key{"chat", "744"}, "main"},
		{a, "", "733", Key{"chat", "733"}, "main"},
		{b, "", "733", Key{"user", "733"}, "main"},
		{b, "заметки", "", Key{"channel", "1000123456"}, "archive"},
	} {
		result, err := test.o.Search(test.title, test.id)
		if err != nil || len(result.Matches) != 1 || result.Matches[0].Key != test.want ||
			result.Matches[0].Folder != test.folder {
			t.Fatalf("search %q %q: %+v %v", test.title, test.id, result, err)
		}
	}
	byID, err := b.Search("", "73")
	if err != nil || len(byID.Matches) != 0 {
		t.Fatalf("exact ID search: %+v %v", byID, err)
	}
	report, err = Compare(partial, b)
	if err != nil || report.First.Complete || report.First.Archive.Reason != ReadError ||
		report.First.FinishedAt != "2026-12-10T10:00:10Z" || !report.Second.Complete ||
		!strings.Contains(report.Scope, "partial") || len(report.OnlyFirst) != 1 {
		t.Fatalf("partial compare: %+v %v", report, err)
	}
	if _, err := Compare(a, partial); err == nil {
		t.Fatal("compared observations with the same owner")
	}
}

func TestPlacementConflict(t *testing.T) {
	a := fixture(t, "a-complete")
	b := fixture(t, "b-complete")
	a.Folders.Archive.Dialogs[0] = a.Folders.Main.Dialogs[0]
	var buf bytes.Buffer
	if err := WriteJSON(&buf, a); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(buf.Bytes()); err == nil {
		t.Fatal("accepted cross-folder conflict in a complete pass")
	}
	a.Folders.Archive.Status, a.Folders.Archive.Reason = Partial, Inconsistent
	buf.Reset()
	if err := WriteJSON(&buf, a); err != nil {
		t.Fatal(err)
	}
	a, err := Parse(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	report, err := Compare(a, b)
	keys := []Key{{"channel", "1000123456"}}
	if err != nil || report.First.Complete || !reflect.DeepEqual(report.First.PlacementConflicts, keys) ||
		!reflect.DeepEqual(report.Common, keys) {
		t.Fatalf("unexpected conflicting comparison: %+v %v", report, err)
	}
}

func TestParseContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(examples, "a-complete.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"version", `"version": 1`, `"version": 2`},
		{"unknown field", `"format":`, `"Format":`},
		{"duplicate member", `"format":`, `"format": 0, "format":`},
		{"numeric ID", `"101"`, `101`},
		{"overflow ID", `"101"`, `"9223372036854775808"`},
		{"leading zero", `"101"`, `"0101"`},
		{"reversed times", `09:00:10Z`, `08:59:59Z`},
		{"time zone", `09:00:10Z`, `09:00:10+00:00`},
		{"out of range date", `12-10T09:00:10Z`, `02-30T09:00:10Z`},
		{"count", `"count": 2`, `"count": 3`},
		{"fractional count", `"count": 2`, `"count": 2.00000000000000001`},
		{"empty reason on complete", `"status": "complete",`, `"status": "complete", "reason": "",`},
		{"partial without reason", `"status": "complete",`, `"status": "partial",`},
		{"not_started with rows", `"status": "complete",`, `"status": "partial", "reason": "not_started",`},
		{"wrong kind", `"kind": "group"`, `"kind": "supergroup"`},
		{"null optional", `"forbidden": false`, `"forbidden": null`},
		{"invalid username", `"forbidden": false`, `"username": "abc\u00a0def"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := bytes.Replace(data, []byte(tc.from), []byte(tc.to), 1)
			if bytes.Equal(data, modified) {
				t.Fatal("test did not modify the fixture")
			}
			if _, err := Parse(modified); err == nil {
				t.Fatal("accepted invalid inventory")
			}
		})
	}
	modified := bytes.Replace(data, []byte(`"count": 2`), []byte(`"count": 2e0`), 1)
	modified = bytes.Replace(modified, []byte(`"101"`), []byte(`"9223372036854775807"`), 1)
	o, err := Parse(modified)
	if err != nil || o.OwnerUserID != "9223372036854775807" {
		t.Fatalf("lost exact numeric values: %v %v", o, err)
	}
}

func TestUTCOrderAndLeapSecond(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(examples, "a-complete.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		start, finish string
		valid         bool
	}{
		{"2026-12-10T09:00:00.900Z", "2026-12-10T09:00:00.9Z", true},
		{"2026-12-10T09:00:00Z", "2026-12-10T09:00:00.9Z", true},
		{"2026-12-10T09:00:00.91Z", "2026-12-10T09:00:00.9Z", false},
		{"2016-12-31T23:59:60.5Z", "2017-01-01T00:00:00Z", true},
	} {
		modified := bytes.Replace(data, []byte("2026-12-10T09:00:00Z"), []byte(tc.start), 1)
		modified = bytes.Replace(modified, []byte("2026-12-10T09:00:10Z"), []byte(tc.finish), 1)
		if _, err := Parse(modified); (err == nil) != tc.valid {
			t.Errorf("start %s, finish %s: %v", tc.start, tc.finish, err)
		}
	}
}
