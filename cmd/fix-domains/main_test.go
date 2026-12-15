package main

import (
	"bytes"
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
		if _, err := database.AddSites(b.name, []string{b.site}); err != nil {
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
	if want := "Sites normalized: 1. Locked blocks skipped: 1.\n"; stdout.String() != want {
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
