package db

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/blocker"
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
		{"add sites", true, func(d *DB) error { _, err := d.AddSites(name, []string{"example.com", "example.org"}); return err }},
		{"remove last site", true, func(d *DB) error { _, err := d.RemoveSites(name, []string{"instagram.com"}); return err }},
		{"add apps", false, func(d *DB) error { _, err := d.AddApps(name, []string{"telegram", "slack"}); return err }},
		{"remove last app", false, func(d *DB) error { _, err := d.RemoveApps(name, []string{"discord"}); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			if err := d.CreateBlock(name); err != nil {
				t.Fatal(err)
			}
			if tc.site {
				if _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
			if err := d.DeactivateActivation(name, before.ActivationID); err != nil {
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
	if _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock(name, false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddApps(name, []string{"discord"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RemoveSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RemoveApps(name, []string{"discord"}); err != nil {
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
		if _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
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

// activeBlock creates a block with one site and one app and activates it.
func activeBlock(t *testing.T, d *DB, name string, locked bool) *BlockDetail {
	t.Helper()
	if err := d.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddApps(name, []string{"discord"}); err != nil {
		t.Fatal(err)
	}
	lockChars := 0
	if locked {
		lockChars = lock.DefaultLockChars
	}
	if err := d.ActivateBlock(name, locked, lockChars); err != nil {
		t.Fatal(err)
	}
	detail, err := d.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.Active || detail.ActivationID == 0 {
		t.Fatalf("activation not recorded: %+v", detail)
	}
	return detail
}

func TestStopBlockOnlyStopsUnlockedBlocks(t *testing.T) {
	d := newTestDB(t)
	activeBlock(t, d, "locked", true)
	activeBlock(t, d, "unlocked", false)
	if err := d.CreateBlock("inactive"); err != nil {
		t.Fatal(err)
	}
	for name, message := range map[string]string{
		"missing":  "was not found",
		"inactive": "is inactive",
		"locked":   "open-turkey unlock",
	} {
		if err := d.StopBlock(name); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("StopBlock(%q) returned %v", name, err)
		}
	}
	if detail, err := d.GetBlock("locked"); err != nil || !detail.Active || !detail.Locked {
		t.Fatalf("stop changed the locked block: %+v, %v", detail, err)
	}
	if err := d.StopBlock("unlocked"); err != nil {
		t.Fatal(err)
	}
	if active, err := d.IsBlockActive("unlocked"); err != nil || active {
		t.Fatalf("unlocked block still active after stop: %v, %v", active, err)
	}
}

func TestDeactivateActivationEndsOnlyTheCheckedActivation(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	first := activeBlock(t, d, name, true)
	if err := d.DeactivateActivation(name, first.ActivationID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeactivateActivation(name, first.ActivationID); err == nil || !strings.Contains(err.Error(), "already deactivated") {
		t.Fatalf("second deactivation returned %v", err)
	}
	if err := d.ActivateBlock(name, true, lock.MaxLockChars); err != nil {
		t.Fatal(err)
	}
	second, err := d.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if second.ActivationID == first.ActivationID {
		t.Fatalf("new activation reused id %d", first.ActivationID)
	}

	// The first activation's ID no longer ends anything.
	if err := d.DeactivateActivation(name, first.ActivationID); err == nil || !strings.Contains(err.Error(), "started again") {
		t.Fatalf("stale activation ID returned %v", err)
	}
	// Another block's activation ID does not end this one either.
	other := activeBlock(t, d, "other", true)
	if err := d.DeactivateActivation(name, other.ActivationID); err == nil {
		t.Fatal("deactivated another block's activation")
	}
	after, err := d.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(second, after) {
		t.Fatalf("activation changed from %+v to %+v", second, after)
	}
}

func TestRemovingLastRuleDeactivatesBlock(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	activeBlock(t, d, name, false)

	active, err := d.RemoveSites(name, []string{"example.com"})
	if err != nil || !active {
		t.Fatalf("RemoveSites returned %v, %v", active, err)
	}
	if still, err := d.IsBlockActive(name); err != nil || !still {
		t.Fatalf("block with an app left was deactivated: %v, %v", still, err)
	}

	active, err = d.RemoveApps(name, []string{"discord"})
	if err != nil || !active {
		t.Fatalf("RemoveApps returned %v, %v", active, err)
	}
	if still, err := d.IsBlockActive(name); err != nil || still {
		t.Fatalf("empty block still active: %v, %v", still, err)
	}

	// Edits of an inactive block report that enforcement needs no refresh.
	if active, err := d.AddSites(name, []string{"example.org"}); err != nil || active {
		t.Fatalf("AddSites on an inactive block returned %v, %v", active, err)
	}
}

func TestActivateBlockRejectsEmptyMissingAndActiveBlocks(t *testing.T) {
	d := newTestDB(t)
	if err := d.CreateBlock("empty"); err != nil {
		t.Fatal(err)
	}
	activeBlock(t, d, "active", false)
	for name, message := range map[string]string{
		"missing": "was not found",
		"empty":   "has no sites or apps",
		"active":  "already active",
	} {
		if err := d.ActivateBlock(name, true, lock.DefaultLockChars); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("ActivateBlock(%q) returned %v", name, err)
		}
	}
	if active, err := d.IsBlockActive("empty"); err != nil || active {
		t.Fatalf("empty block was activated: %v, %v", active, err)
	}
	if detail, err := d.GetBlock("active"); err != nil || detail.Locked {
		t.Fatalf("second activation changed the block: %+v, %v", detail, err)
	}
}

// TestNormalizeSiteDomainsSkipsLockedBlocks normalizes the unlocked blocks,
// whether active or not, and reports each locked block once.
func TestNormalizeSiteDomainsSkipsLockedBlocks(t *testing.T) {
	d := newTestDB(t)
	for _, b := range []struct {
		name  string
		sites []string
	}{
		{"a locked", []string{"HTTPS://A.com/", "B.com", "c.com"}},
		{"b active", []string{"https://d.com"}},
		{"c inactive", []string{"E.com", "f.com"}},
	} {
		if err := d.CreateBlock(b.name); err != nil {
			t.Fatal(err)
		}
		if _, err := d.AddSites(b.name, b.sites); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ActivateBlock("a locked", true, 10); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock("b active", false, 0); err != nil {
		t.Fatal(err)
	}

	updated, skipped, err := d.NormalizeSiteDomains(blocker.NormalizeDomain)
	if err != nil {
		t.Fatal(err)
	}
	if updated != 2 || !reflect.DeepEqual(skipped, []string{"a locked"}) {
		t.Errorf("updated %d, skipped %+v", updated, skipped)
	}
	for name, want := range map[string][]string{
		"a locked":   {"B.com", "HTTPS://A.com/", "c.com"},
		"b active":   {"d.com"},
		"c inactive": {"e.com", "f.com"},
	} {
		detail, err := d.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(detail.Sites, want) {
			t.Errorf("block %q sites = %v, want %v", name, detail.Sites, want)
		}
	}
}

func TestListBlocksStatusesAndActiveEnforcement(t *testing.T) {
	d := newTestDB(t)

	// Verify indexes exist on sites(block_id) and apps(block_id).
	for _, idx := range []string{"idx_sites_block_id", "idx_apps_block_id"} {
		var name string
		if err := d.conn.QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&name); err != nil {
			t.Fatalf("expected index %s to exist: %v", idx, err)
		}
	}

	// Empty DB enforcement check.
	hasActive, domains, apps, err := d.GetActiveEnforcement()
	if err != nil || hasActive || len(domains) != 0 || len(apps) != 0 {
		t.Fatalf("empty GetActiveEnforcement() = (%v, %v, %v, %v)", hasActive, domains, apps, err)
	}

	for _, name := range []string{"social", "games", "work"} {
		if err := d.CreateBlock(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.AddSites("social", []string{"instagram.com", "reddit.com", "x.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddApps("social", []string{"discord", "telegram"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddSites("games", []string{"reddit.com", "steam.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddApps("games", []string{"steam", "discord"}); err != nil {
		t.Fatal(err)
	}

	// ListBlocks counts must be exact without Cartesian inflation.
	blocks, err := d.ListBlocks()
	if err != nil {
		t.Fatal(err)
	}
	wantCounts := map[string][2]int{
		"games":  {2, 2},
		"social": {3, 2},
		"work":   {0, 0},
	}
	if len(blocks) != len(wantCounts) {
		t.Fatalf("ListBlocks returned %d blocks, want %d", len(blocks), len(wantCounts))
	}
	for _, b := range blocks {
		want := wantCounts[b.Name]
		if b.SiteCount != want[0] || b.AppCount != want[1] {
			t.Errorf("block %q counts = (%d, %d), want %v", b.Name, b.SiteCount, b.AppCount, want)
		}
	}

	if err := d.ActivateBlock("social", true, 300); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock("games", false, 0); err != nil {
		t.Fatal(err)
	}

	statuses, err := d.ListBlockStatuses()
	if err != nil {
		t.Fatal(err)
	}
	wantStatuses := []BlockStatus{
		{Name: "games", Active: true, Locked: false, LockChars: 0},
		{Name: "social", Active: true, Locked: true, LockChars: 300},
		{Name: "work", Active: false, Locked: false, LockChars: 0},
	}
	if !reflect.DeepEqual(statuses, wantStatuses) {
		t.Fatalf("ListBlockStatuses() = %+v, want %+v", statuses, wantStatuses)
	}

	hasActive, domains, apps, err = d.GetActiveEnforcement()
	if err != nil {
		t.Fatal(err)
	}
	if !hasActive {
		t.Fatal("expected hasActive=true")
	}
	wantDomains := []string{"instagram.com", "reddit.com", "steam.com", "x.com"}
	wantApps := []string{"discord", "steam", "telegram"}
	if !reflect.DeepEqual(domains, wantDomains) {
		t.Fatalf("domains = %v, want %v", domains, wantDomains)
	}
	if !reflect.DeepEqual(apps, wantApps) {
		t.Fatalf("apps = %v, want %v", apps, wantApps)
	}
}
