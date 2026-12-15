package main

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/db"
)

// TestRunSkipsLockedBlocks reproduces a database with a locked block listed
// before an unlocked one. The locked block gets a warning and the unlocked
// block is still normalized.
func TestRunSkipsLockedBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocks.db")
	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct{ name, site string }{
		{"locked", "HTTPS://Locked.com/"},
		{"open", "https://open.com/path"},
	} {
		if err := database.CreateBlock(b.name); err != nil {
			t.Fatal(err)
		}
		if _, _, err := database.AddSites(b.name, []string{b.site}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.ActivateBlock("locked", true, 10); err != nil {
		t.Fatal(err)
	}
	database.Close()

	var stdout, stderr bytes.Buffer
	if err := run(path, &stdout, &stderr); err != nil {
		t.Fatalf("run failed: %v\nstderr: %s", err, stderr.String())
	}
	if want := "Sites normalized: 1. Repeated sites removed: 0. Invalid sites removed: 0. Locked blocks skipped: 1.\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "block 'locked' is locked, so its sites were left as saved") {
		t.Errorf("missing warning for the locked block, stderr: %q", stderr.String())
	}

	// run closed the database, so reopening it works and shows the result.
	database, err = db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for name, want := range map[string][]string{"locked": {"HTTPS://Locked.com/"}, "open": {"open.com"}} {
		detail, err := database.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(detail.Sites, want) {
			t.Errorf("block %q sites = %v, want %v", name, detail.Sites, want)
		}
	}
}

// TestRunMergesDuplicatesAndRemovesEmptySites normalizes sites saved before
// add-site normalized and validated them. A site whose normalized domain the
// block already has is deleted instead of repeated, and a site that names no
// host is deleted and reported, since no enforcement layer could block it. An
// active block left with nothing to block is stopped. A second run changes
// nothing.
func TestRunMergesDuplicatesAndRemovesEmptySites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocks.db")
	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"solo", "work"} {
		if err := database.CreateBlock(name); err != nil {
			t.Fatal(err)
		}
	}
	database.Close()

	// Write the old rows directly, as earlier versions saved them.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		INSERT INTO sites (block_id, domain) SELECT id, 'a.com' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, 'https://a.com/' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, 'HTTPS://A.COM/x' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, 'https://' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, '' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, 'https://B.com' FROM blocks WHERE name = 'work';
		INSERT INTO sites (block_id, domain) SELECT id, 'https://' FROM blocks WHERE name = 'solo';
		INSERT INTO active_blocks (block_id) SELECT id FROM blocks;
	`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	var stdout, stderr bytes.Buffer
	if err := run(path, &stdout, &stderr); err != nil {
		t.Fatalf("run failed: %v\nstderr: %s", err, stderr.String())
	}
	if want := "Sites normalized: 1. Repeated sites removed: 2. Invalid sites removed: 3. Locked blocks skipped: 0.\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	for _, want := range []string{`"https://" from block 'work'`, `"" from block 'work'`, `"https://" from block 'solo'`, "stopped block 'solo'"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr does not mention %s: %q", want, stderr.String())
		}
	}

	check := func(run int) {
		t.Helper()
		database, err := db.OpenDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		for name, want := range map[string]struct {
			sites  []string
			active bool
		}{
			"work": {[]string{"a.com", "b.com"}, true},
			"solo": {nil, false},
		} {
			detail, err := database.GetBlock(name)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(detail.Sites, want.sites) || detail.Active != want.active {
				t.Errorf("run %d: block %q has sites %v, active %v; want %v, %v", run, name, detail.Sites, detail.Active, want.sites, want.active)
			}
		}
	}
	check(1)

	stdout.Reset()
	stderr.Reset()
	if err := run(path, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "Sites normalized: 0.") {
		t.Errorf("second run printed %q and %q", stdout.String(), stderr.String())
	}
	check(2)
}
