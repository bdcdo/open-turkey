package db

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/lock"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	database, err := OpenDB(filepath.Join(t.TempDir(), "blocks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	return database
}

func TestLockedBlockRejectsEdits(t *testing.T) {
	const name = "social media"
	for _, tc := range []struct {
		name string
		site bool
		edit func(*DB) error
	}{
		{"add sites", true, func(d *DB) error { return d.AddSites(name, []string{"example.com", "example.org"}) }},
		{"remove last site", true, func(d *DB) error { return d.RemoveSites(name, []string{"instagram.com"}) }},
		{"add apps", false, func(d *DB) error { return d.AddApps(name, []string{"telegram", "slack"}) }},
		{"remove last app", false, func(d *DB) error { return d.RemoveApps(name, []string{"discord"}) }},
		{"normalize a site", true, func(d *DB) error {
			sites, err := d.GetAllSitesRaw()
			if err != nil {
				return err
			}
			return d.UpdateSiteDomain(sites[0].ID, "example.com")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			if err := d.CreateBlock(name); err != nil {
				t.Fatal(err)
			}
			if tc.site {
				if err := d.AddSites(name, []string{"instagram.com"}); err != nil {
					t.Fatal(err)
				}
			} else if err := d.AddApps(name, []string{"discord"}); err != nil {
				t.Fatal(err)
			}
			if err := d.ActivateBlock(name, true, 300); err != nil {
				t.Fatal(err)
			}
			before, err := d.GetBlock(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.RemoveBlock(name); err == nil {
				t.Fatal("deleted a locked block")
			}
			if err := tc.edit(d); err == nil || !strings.Contains(err.Error(), "open-turkey unlock") {
				t.Errorf("expected instructions to unlock the block, got %v", err)
			}
			after, err := d.GetBlock(name)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("locked block changed from %+v to %+v", before, after)
			}
			if err := d.DeactivateBlock(name); err != nil {
				t.Fatal(err)
			}
			if err := tc.edit(d); err != nil {
				t.Fatalf("edit after unlock: %v", err)
			}
		})
	}
}

func TestActiveUnlockedBlockAllowsEdits(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	if err := d.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock(name, false, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.AddSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if err := d.AddApps(name, []string{"discord"}); err != nil {
		t.Fatal(err)
	}
	if err := d.RemoveSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if err := d.RemoveApps(name, []string{"discord"}); err != nil {
		t.Fatal(err)
	}
}

func TestActivateBlockChecksChallengeLength(t *testing.T) {
	for _, tc := range []struct {
		locked    bool
		lockChars int
		valid     bool
	}{
		{true, lock.MinLockChars, true},
		{true, lock.MaxLockChars, true},
		{false, 0, true},
		{true, -5, false},
		{true, 0, false},
		{true, lock.MaxLockChars + 1, false},
		{true, 1 << 40, false},
	} {
		d := newTestDB(t)
		const name = "social media"
		if err := d.CreateBlock(name); err != nil {
			t.Fatal(err)
		}
		if err := d.AddSites(name, []string{"instagram.com"}); err != nil {
			t.Fatal(err)
		}
		err := d.ActivateBlock(name, tc.locked, tc.lockChars)
		if (err == nil) != tc.valid {
			t.Fatalf("ActivateBlock(locked=%v, lockChars=%d) returned %v", tc.locked, tc.lockChars, err)
		}
		detail, err := d.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Active != tc.valid || detail.Locked != (tc.valid && tc.locked) || (tc.valid && detail.LockChars != tc.lockChars) {
			t.Errorf("ActivateBlock(locked=%v, lockChars=%d) saved %+v", tc.locked, tc.lockChars, detail)
		}
	}
}
