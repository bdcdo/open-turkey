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
		{"add sites", true, func(d *DB) error { _, _, err := d.AddSites(name, []string{"example.com", "example.org"}); return err }},
		{"remove last site", true, func(d *DB) error { _, err := d.RemoveSites(name, []string{"instagram.com"}); return err }},
		{"add apps", false, func(d *DB) error { _, _, err := d.AddApps(name, []string{"telegram", "slack"}); return err }},
		{"remove last app", false, func(d *DB) error { _, err := d.RemoveApps(name, []string{"discord"}); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			if err := d.CreateBlock(name); err != nil {
				t.Fatal(err)
			}
			if tc.site {
				if _, _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
	if _, _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock(name, false, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
		if _, _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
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
	if _, _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
	if _, active, err := d.AddSites(name, []string{"example.org"}); err != nil || active {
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
// whether active or not, merges a site into the normalized domain its block
// already has, and reports each locked block once. A locked block keeps even
// a site that names no host.
func TestNormalizeSiteDomainsSkipsLockedBlocks(t *testing.T) {
	d := newTestDB(t)
	for _, b := range []struct {
		name  string
		sites []string
	}{
		{"a locked", []string{"HTTPS://A.com/", "B.com", "c.com", "https://"}},
		{"b active", []string{"https://d.com"}},
		{"c inactive", []string{"E.com", "f.com", "https://F.com/"}},
	} {
		if err := d.CreateBlock(b.name); err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.AddSites(b.name, b.sites); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ActivateBlock("a locked", true, 10); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock("b active", false, 0); err != nil {
		t.Fatal(err)
	}

	report, err := d.NormalizeSiteDomains(blocker.NormalizeDomain)
	if err != nil {
		t.Fatal(err)
	}
	if want := (SiteNormalization{Updated: 2, Merged: 1, Skipped: []string{"a locked"}}); !reflect.DeepEqual(report, want) {
		t.Errorf("report = %+v, want %+v", report, want)
	}
	for name, want := range map[string][]string{
		"a locked":   {"B.com", "HTTPS://A.com/", "c.com", "https://"},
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

	// Lookups by block use the unique indexes, which start with block_id.
	for table, idx := range map[string]string{"sites": "idx_sites_block_domain", "apps": "idx_apps_block_process"} {
		var id, parent, notused int
		var plan string
		if err := d.conn.QueryRow("EXPLAIN QUERY PLAN SELECT * FROM "+table+" WHERE block_id = 1").Scan(&id, &parent, &notused, &plan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, idx) {
			t.Errorf("lookup in %s by block_id: plan %q does not use %s", table, plan, idx)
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
	if _, _, err := d.AddSites("social", []string{"instagram.com", "reddit.com", "x.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddApps("social", []string{"discord", "telegram"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddSites("games", []string{"reddit.com", "steam.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AddApps("games", []string{"steam", "discord"}); err != nil {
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

// TestOpenDBMergesDuplicateRules opens a database saved before the unique
// indexes, in which a locked active block and an inactive block hold repeated
// sites and apps, some differing only in case or surrounding spaces, and blank
// ones. OpenDB deletes the blank rows, keeps one row per value and block, with
// process names trimmed and in lowercase, and leaves the activation and its
// lock as they were, so the same sites and apps stay blocked. It swaps the
// older indexes for the unique ones. Opening the database again changes
// nothing.
func TestOpenDBMergesDuplicateRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	d, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	// Swap the unique indexes for the indexes of older databases.
	if _, err := d.conn.Exec(`
		DROP INDEX idx_sites_block_domain;
		DROP INDEX idx_apps_block_process;
		CREATE INDEX idx_sites_block_id ON sites(block_id);
		CREATE INDEX idx_apps_block_id  ON apps(block_id);
		INSERT INTO blocks (id, name) VALUES (1, 'locked'), (2, 'open');
		INSERT INTO sites (block_id, domain) VALUES
			(1, 'a.com'), (1, 'a.com'), (1, 'b.com'), (1, 'a.com'), (1, ''),
			(2, 'a.com'), (2, 'c.com'), (2, 'c.com'), (2, '  ');
		INSERT INTO apps (block_id, process_name) VALUES
			(1, 'Discord'), (1, 'discord'), (1, 'DISCORD'), (1, ''),
			(2, 'Steam'), (2, 'steam'), (2, ' Slack' || char(9)), (2, '  ');
		INSERT INTO active_blocks (block_id, locked, lock_chars) VALUES (1, 1, 300);
	`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	want := map[string]*BlockDetail{
		"locked": {Sites: []string{"a.com", "b.com"}, Apps: []string{"discord"}, Active: true, ActivationID: 1, Locked: true, LockChars: 300},
		"open":   {Sites: []string{"a.com", "c.com"}, Apps: []string{"slack", "steam"}},
	}
	for open := 1; open <= 2; open++ {
		d, err = OpenDB(path)
		if err != nil {
			t.Fatalf("open %d: %v", open, err)
		}
		for name, w := range want {
			detail, err := d.GetBlock(name)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(detail.Sites, w.Sites) || !reflect.DeepEqual(detail.Apps, w.Apps) ||
				detail.Active != w.Active || detail.ActivationID != w.ActivationID ||
				detail.Locked != w.Locked || detail.LockChars != w.LockChars {
				t.Errorf("open %d: block %q = %+v, want %+v", open, name, detail, w)
			}
		}

		// The locked block still blocks exactly what it blocked before.
		_, domains, apps, err := d.GetActiveEnforcement()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(domains, []string{"a.com", "b.com"}) || !reflect.DeepEqual(apps, []string{"discord"}) {
			t.Errorf("open %d: enforcing %v and %v", open, domains, apps)
		}
		var indexes string
		if err := d.conn.QueryRow(`
			SELECT group_concat(name, ' ') FROM (
				SELECT name FROM sqlite_master WHERE type = 'index' AND name LIKE 'idx_%' ORDER BY name)
		`).Scan(&indexes); err != nil {
			t.Fatal(err)
		}
		if want := "idx_apps_block_process idx_sites_block_domain"; indexes != want {
			t.Errorf("open %d: indexes %q, want %q", open, indexes, want)
		}
		if open == 2 {
			break
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	defer d.Close()

	// The unique indexes reject a repeated row even from a writer that does not
	// go through AddSites or AddApps.
	for _, insert := range []string{
		"INSERT INTO sites (block_id, domain) VALUES (1, 'a.com')",
		"INSERT INTO apps (block_id, process_name) VALUES (2, 'steam')",
	} {
		if _, err := d.conn.Exec(insert); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
			t.Errorf("%s returned %v, want a UNIQUE constraint error", insert, err)
		}
	}
}

// TestAddReportsExistingRules adds values the block already has, including a
// value repeated in one call. Each is saved once and reported as existing.
func TestAddReportsExistingRules(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	if err := d.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if existing, _, err := d.AddSites(name, []string{"a.com", "b.com", "a.com"}); err != nil || !reflect.DeepEqual(existing, []string{"a.com"}) {
		t.Fatalf("AddSites returned %v, %v", existing, err)
	}
	if existing, _, err := d.AddSites(name, []string{"c.com", "b.com"}); err != nil || !reflect.DeepEqual(existing, []string{"b.com"}) {
		t.Fatalf("AddSites returned %v, %v", existing, err)
	}
	if existing, _, err := d.AddApps(name, []string{"discord", "discord"}); err != nil || !reflect.DeepEqual(existing, []string{"discord"}) {
		t.Fatalf("AddApps returned %v, %v", existing, err)
	}
	detail, err := d.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detail.Sites, []string{"a.com", "b.com", "c.com"}) || !reflect.DeepEqual(detail.Apps, []string{"discord"}) {
		t.Errorf("block holds %v and %v", detail.Sites, detail.Apps)
	}
}
