package store

import (
	"maps"
	"os"
	"testing"
	"time"
)

func TestSaveLoadPersistsAutoRerunLast(t *testing.T) {
	dir := t.TempDir()
	last := time.Date(2026, 4, 14, 12, 0, 0, 0, time.UTC)

	if err := Save(dir, DB{
		AutoMerge:  map[string]bool{"org/repo#1": true},
		AutoRerun:  map[string]bool{"org/repo#2": true},
		AutoRebase: map[string]int{"org/repo#3": 2, "org/repo#4": 1},
		AutoRerunLast: map[string]time.Time{
			"org/repo#2": last,
			"stale#3":    last.Add(time.Hour),
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	db, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if !db.AutoMerge["org/repo#1"] {
		t.Fatal("missing automerge entry")
	}

	if !db.AutoRerun["org/repo#2"] {
		t.Fatal("missing autorerun entry")
	}

	if !maps.Equal(db.AutoRebase, map[string]int{"org/repo#3": 2, "org/repo#4": 1}) {
		t.Fatalf("unexpected autorebase queue: %v", db.AutoRebase)
	}

	if !db.AutoRerunLast["org/repo#2"].Equal(last) {
		t.Fatalf("expected autorerun timestamp %s, got %s", last, db.AutoRerunLast["org/repo#2"])
	}

	if _, ok := db.AutoRerunLast["stale#3"]; ok {
		t.Fatal("stored timestamp for PR that is not in auto_rerun")
	}
}

func TestLoadReturnsMalformedYAMLError(t *testing.T) {
	dir := t.TempDir()

	if err := Save(dir, DB{}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if err := os.WriteFile(Path(dir), []byte("auto_merge: ["), 0o600); err != nil {
		t.Fatalf("write malformed db: %v", err)
	}

	if _, err := Load(dir); err == nil {
		t.Fatal("expected malformed YAML error")
	}
}

// Waiting for resolved comments used to be asked for per PR, in a list the
// file no longer has. A file from then still loads, and every PR in it waits
// for its comments, which is what the list said.
func TestLoadAcceptsTheListOfAnOlderVersion(t *testing.T) {
	dir := t.TempDir()
	old := "auto_merge:\n- org/repo#1\nauto_merge_resolved:\n- org/repo#1\n"

	if err := os.WriteFile(Path(dir), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := Load(dir)
	if err != nil || !db.AutoMerge["org/repo#1"] || len(db.AutoMergeAnyComments) != 0 {
		t.Fatalf("expected the old file to load with no PR ignoring comments, got %+v, %v", db, err)
	}
}

func TestSaveLoadKeepsConditionsWithAutomergeOnOrOff(t *testing.T) {
	dir := t.TempDir()
	approvals := map[string]int{"org/repo#1": 2, "org/repo#9": 3}
	anyComments := map[string]bool{"org/repo#1": true, "org/repo#9": true}

	delays := map[string]time.Duration{"org/repo#1": time.Hour, "org/repo#9": 0}

	if err := Save(dir, DB{
		AutoMerge:            map[string]bool{"org/repo#1": true},
		AutoMergeApprovals:   approvals,
		AutoMergeAnyComments: anyComments,
		AutoMergeDelays:      delays,
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	db, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if !maps.Equal(db.AutoMergeApprovals, approvals) {
		t.Fatalf("unexpected approvals conditions: %v", db.AutoMergeApprovals)
	}

	if !maps.Equal(db.AutoMergeAnyComments, anyComments) {
		t.Fatalf("unexpected comments conditions: %v", db.AutoMergeAnyComments)
	}

	// No delay is a choice too, and must not get lost as an empty value.
	if !maps.Equal(db.AutoMergeDelays, delays) {
		t.Fatalf("unexpected delays: %v", db.AutoMergeDelays)
	}
}

func TestSaveLoadPersistsPaused(t *testing.T) {
	dir := t.TempDir()

	db, err := Load(dir)
	if err != nil || db.Paused {
		t.Fatalf("expected paused to default to false on missing file, got %v, err %v", db.Paused, err)
	}

	if err := Save(dir, DB{Paused: true}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	db, err = Load(dir)
	if err != nil || !db.Paused {
		t.Fatalf("expected paused=true after reload, got %v, err %v", db.Paused, err)
	}
}
