package planfile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCreateOpenRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plan")
	type record struct {
		Name string `json:"name"`
	}
	want := record{Name: "sample"}
	digest, err := Create(dir, "record.json", want)
	if err != nil {
		t.Fatal(err)
	}
	if digest == "" {
		t.Fatal("missing digest")
	}
	root, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var got record
	if _, err := Read(root, "record.json", &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if _, err := Create(dir, "other.json", want); err == nil {
		t.Fatal("existing directory was reused")
	}
}

func TestRefusesReachableRecords(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows reachability is the NTFS DACL, which mode bits cannot
		// describe and chmod cannot relax; privateObject covers it there.
		t.Skip("mode bits do not describe Windows reachability")
	}
	dir := filepath.Join(t.TempDir(), "plan")
	if _, err := Create(dir, "record.json", struct{}{}); err != nil {
		t.Fatal(err)
	}
	root, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	if err := os.Chmod(filepath.Join(dir, "record.json"), 0644); err != nil {
		t.Fatal(err)
	}
	root, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, "record.json", &struct{}{}); err == nil {
		t.Fatal("reachable record was read")
	}
	root.Close()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("reachable directory was opened")
	}
}
