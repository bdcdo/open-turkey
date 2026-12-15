package db

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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
		{"add sites", true, func(d *DB) error {
			_, _, _, err := d.AddSites(name, []string{"example.com", "example.org"})
			return err
		}},
		{"remove last site", true, func(d *DB) error { _, err := d.RemoveSites(name, []string{"instagram.com"}); return err }},
		{"add apps", false, func(d *DB) error { _, _, _, err := d.AddApps(name, []string{"telegram", "slack"}); return err }},
		{"remove last app", false, func(d *DB) error { _, err := d.RemoveApps(name, []string{"discord"}); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			if err := d.CreateBlock(name); err != nil {
				t.Fatal(err)
			}
			if tc.site {
				if _, _, _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
					t.Fatal(err)
				}
			} else if _, _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
	if _, _, _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateBlock(name, false, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddSites(name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
		if _, _, _, err := d.AddSites(name, []string{"instagram.com"}); err != nil {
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
	if _, _, _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddApps(name, []string{"discord"}); err != nil {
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
	if _, _, active, err := d.AddSites(name, []string{"example.org"}); err != nil || active {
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

func TestListBlocksStatusesAndActiveEnforcement(t *testing.T) {
	d := newTestDB(t)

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
	if _, _, _, err := d.AddSites("social", []string{"instagram.com", "reddit.com", "x.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddApps("social", []string{"discord", "telegram"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddSites("games", []string{"reddit.com", "steam.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddApps("games", []string{"steam", "discord"}); err != nil {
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

// TestOpenDBMigratesLegacyRules opens databases saved by older versions, with
// user_version 0: one from before the unique indexes and one that already has
// them. Both hold sites and apps in other spellings of the same value, blank
// ones and sites that name no host, in a locked active block and in an
// inactive one. OpenDB saves each value in its normalized form, deletes the
// ones that name nothing to block, such as a value with a newline, and keeps
// the oldest row of each repeated value. It leaves the activation and its lock as they were, so the locked
// block blocks exactly what the enforcement layers blocked before. Opening the
// migrated database again neither changes it nor waits for the write lock.
func TestOpenDBMigratesLegacyRules(t *testing.T) {
	for _, layout := range []struct{ name, sql string }{
		{"before the unique indexes", `
			DROP INDEX idx_sites_block_domain;
			DROP INDEX idx_apps_block_process;
			CREATE INDEX idx_sites_block_id ON sites(block_id);
			CREATE INDEX idx_apps_block_id  ON apps(block_id);
			INSERT INTO blocks (id, name) VALUES (1, 'locked'), (2, 'open');
			INSERT INTO sites (block_id, domain) VALUES (2, 'c.com'), (1, 'b.com');
			INSERT INTO apps (block_id, process_name) VALUES (2, 'steam'), (1, 'discord');
		`},
		{"with the unique indexes", `
			INSERT INTO blocks (id, name) VALUES (1, 'locked'), (2, 'open');
		`},
	} {
		t.Run(layout.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "old.db")
			d, err := OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			// Site 101 is the oldest spelling of a.com in the locked block, so
			// it is the row that stays. The first layout also repeats values
			// exactly, which only a database without the unique indexes holds.
			if _, err := d.conn.Exec(`PRAGMA user_version = 0;` + layout.sql + `
				INSERT INTO sites (id, block_id, domain) VALUES
					(101, 1, 'HTTPS://A.com/'), (102, 1, 'a.com'), (103, 1, 'https://B.com:443/x'),
					(104, 1, ''), (105, 1, 'https://'), (106, 1, 'C.com..'), (107, 1, 'b.com'),
					(108, 1, 'a.com?ref=x'), (109, 1, 'a.com' || char(10) || '6.6.6.6 bank.com'),
					(201, 2, 'https://a.com'), (202, 2, 'c.com'), (203, 2, '  '), (204, 2, '/'), (205, 2, '.c.com#x');
				INSERT INTO apps (block_id, process_name) VALUES
					(1, 'Éditeur'), (1, 'éditeur'), (1, ' Discord' || char(9)), (1, ''),
					(2, 'Steam'), (2, '  ');
				INSERT INTO active_blocks (id, block_id, locked, lock_chars) VALUES (7, 1, 1, 300);
			`); err != nil {
				t.Fatal(err)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}

			holder, err := OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { holder.Close() })
			checkMigratedRules(t, holder)

			// The unique indexes reject a repeated row even from a writer that
			// does not go through AddSites or AddApps.
			for _, insert := range []string{
				"INSERT INTO sites (block_id, domain) VALUES (1, 'a.com')",
				"INSERT INTO apps (block_id, process_name) VALUES (2, 'steam')",
			} {
				if _, err := holder.conn.Exec(insert); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
					t.Errorf("%s returned %v, want a UNIQUE constraint error", insert, err)
				}
			}

			// A second open finds the current version and only reads, so it
			// succeeds while another connection holds the write lock.
			holdWriteLock(t, holder)
			again, err := openDB(path, 100*time.Millisecond)
			if err != nil {
				t.Fatalf("reopening the migrated database: %v", err)
			}
			defer again.Close()
			checkMigratedRules(t, again)
		})
	}
}

// checkMigratedRules checks the database that TestOpenDBMigratesLegacyRules
// migrated.
func checkMigratedRules(t *testing.T, d *DB) {
	t.Helper()
	want := map[string]*BlockDetail{
		"locked": {Sites: []string{"a.com", "b.com", "c.com"}, Apps: []string{"discord", "éditeur"}, Active: true, ActivationID: 7, Locked: true, LockChars: 300},
		"open":   {Sites: []string{"a.com", "c.com"}, Apps: []string{"steam"}},
	}
	for name, w := range want {
		detail, err := d.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(detail.Sites, w.Sites) || !reflect.DeepEqual(detail.Apps, w.Apps) ||
			detail.Active != w.Active || detail.ActivationID != w.ActivationID ||
			detail.Locked != w.Locked || detail.LockChars != w.LockChars {
			t.Errorf("block %q = %+v, want %+v", name, detail, w)
		}
	}

	// These are the lists the layers derived from the old values, normalizing
	// them and skipping the blank ones, so the migration changes nothing that
	// is enforced.
	_, domains, apps, err := d.GetActiveEnforcement()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(domains, []string{"a.com", "b.com", "c.com"}) || !reflect.DeepEqual(apps, []string{"discord", "éditeur"}) {
		t.Errorf("enforcing %v and %v", domains, apps)
	}

	var oldest int
	var indexes string
	if err := d.conn.QueryRow(`
		SELECT
			(SELECT id FROM sites WHERE block_id = 1 AND domain = 'a.com'),
			(SELECT group_concat(name, ' ') FROM (
				SELECT name FROM sqlite_master WHERE type = 'index' AND name LIKE 'idx_%' ORDER BY name))
	`).Scan(&oldest, &indexes); err != nil {
		t.Fatal(err)
	}
	version, err := userVersion(d.conn.QueryRow)
	if err != nil {
		t.Fatal(err)
	}
	if oldest != 101 {
		t.Errorf("kept site %d for a.com, want the oldest, 101", oldest)
	}
	if version != schemaVersion {
		t.Errorf("user_version = %d, want %d", version, schemaVersion)
	}
	if want := "idx_apps_block_process idx_sites_block_domain"; indexes != want {
		t.Errorf("indexes %q, want %q", indexes, want)
	}
}

// TestOpenDBMigratesVersion1Sites opens a database saved at version 1, whose
// sites are normalized with the older rules.NormalizeDomain: some are repeats
// of a host name with a query, a fragment or a leading dot, and others are no
// host name at all, such as a value with a newline that would add a line to
// /etc/hosts. OpenDB saves each one as a host name or deletes it and keeps the
// oldest row of each repeated host. Every activation and lock stays as it was,
// even in the block that the migration leaves without sites. Opening the
// migrated database again neither changes it nor waits for the write lock.
func TestOpenDBMigratesVersion1Sites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	d, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	const injection = `'a.com' || char(10) || '6.6.6.6 bank.com'`
	if _, err := d.conn.Exec(`
		PRAGMA user_version = 1;
		INSERT INTO blocks (id, name) VALUES (1, 'locked'), (2, 'open'), (3, 'emptied');
		INSERT INTO sites (id, block_id, domain) VALUES
			(101, 1, 'example.com'), (102, 1, 'example.com?ref=x'), (103, 1, 'example.com#x'),
			(104, 1, '.example.com'), (105, 1, 'b.com?x'), (106, 1, ` + injection + `),
			(107, 1, '[::1]:80'), (108, 1, 'exa mple.com'), (109, 1, '*.c.com'),
			(201, 2, '.d.com'), (202, 2, 'd.com#top'), (203, 2, 'x' || char(9) || 'y.com'),
			(301, 3, ` + injection + `);
		INSERT INTO apps (block_id, process_name) VALUES (1, 'discord'), (2, 'steam');
		INSERT INTO active_blocks (id, block_id, locked, lock_chars) VALUES (7, 1, 1, 300), (9, 3, 1, 50);
	`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	holder, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	checkMigratedVersion1Sites(t, holder)
	if _, err := holder.conn.Exec("INSERT INTO sites (block_id, domain) VALUES (1, 'example.com')"); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Errorf("a repeated site returned %v, want a UNIQUE constraint error", err)
	}

	// A second open finds the current version and only reads, so it succeeds
	// while another connection holds the write lock.
	holdWriteLock(t, holder)
	again, err := openDB(path, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("reopening the migrated database: %v", err)
	}
	defer again.Close()
	checkMigratedVersion1Sites(t, again)
}

// checkMigratedVersion1Sites checks the database that
// TestOpenDBMigratesVersion1Sites migrated.
func checkMigratedVersion1Sites(t *testing.T, d *DB) {
	t.Helper()
	want := map[string]*BlockDetail{
		"locked":  {Sites: []string{"b.com", "c.com", "example.com"}, Apps: []string{"discord"}, Active: true, ActivationID: 7, Locked: true, LockChars: 300},
		"open":    {Sites: []string{"d.com"}, Apps: []string{"steam"}},
		"emptied": {Active: true, ActivationID: 9, Locked: true, LockChars: 50},
	}
	for name, w := range want {
		detail, err := d.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(detail.Sites) != fmt.Sprint(w.Sites) || fmt.Sprint(detail.Apps) != fmt.Sprint(w.Apps) ||
			detail.Active != w.Active || detail.ActivationID != w.ActivationID ||
			detail.Locked != w.Locked || detail.LockChars != w.LockChars {
			t.Errorf("block %q = %+v, want %+v", name, detail, w)
		}
	}

	_, domains, _, err := d.GetActiveEnforcement()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(domains, []string{"b.com", "c.com", "example.com"}) {
		t.Errorf("enforcing %v, want [b.com c.com example.com]", domains)
	}

	// The oldest row of each repeated host stays.
	var kept string
	if err := d.conn.QueryRow(`SELECT group_concat(id, ' ') FROM (SELECT id FROM sites ORDER BY id)`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != "101 105 109 201" {
		t.Errorf("kept sites %s, want 101 105 109 201", kept)
	}
	version, err := userVersion(d.conn.QueryRow)
	if err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Errorf("user_version = %d, want %d", version, schemaVersion)
	}
}

// TestOpenDBMigratesNegativeVersion opens a database whose user_version no
// version of Open Turkey saves. OpenDB runs every step instead of failing.
func TestOpenDBMigratesNegativeVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "negative.db")
	d, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.conn.Exec(`
		PRAGMA user_version = -1;
		INSERT INTO blocks (id, name) VALUES (1, 'work');
		INSERT INTO sites (block_id, domain) VALUES (1, '.a.com');
	`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err = OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	detail, err := d.GetBlock("work")
	if err != nil {
		t.Fatal(err)
	}
	version, err := userVersion(d.conn.QueryRow)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detail.Sites, []string{"a.com"}) || version != schemaVersion {
		t.Errorf("sites %v at version %d, want [a.com] at %d", detail.Sites, version, schemaVersion)
	}
}

// TestEditsSaveNormalizedValues edits a block with values in other spellings,
// repeated in one call and naming nothing to block, as a writer other than the
// CLI could pass them. The block holds each value once, in normalized form,
// and an edit with an invalid value fails, quotes it and saves nothing.
func TestEditsSaveNormalizedValues(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	if err := d.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if added, existing, _, err := d.AddSites(name, []string{"a.com", "HTTPS://B.com/x", "b.com"}); err != nil || added != 2 || len(existing) != 0 {
		t.Fatalf("AddSites returned %d, %v, %v", added, existing, err)
	}
	if added, existing, _, err := d.AddSites(name, []string{"c.com", "https://A.com"}); err != nil || added != 1 || !reflect.DeepEqual(existing, []string{"a.com"}) {
		t.Fatalf("AddSites returned %d, %v, %v", added, existing, err)
	}
	if added, existing, _, err := d.AddApps(name, []string{" Discord ", "discord", "Éditeur"}); err != nil || added != 2 || len(existing) != 0 {
		t.Fatalf("AddApps returned %d, %v, %v", added, existing, err)
	}
	if added, existing, _, err := d.AddApps(name, []string{"steam", "DISCORD"}); err != nil || added != 1 || !reflect.DeepEqual(existing, []string{"discord"}) {
		t.Fatalf("AddApps returned %d, %v, %v", added, existing, err)
	}
	if _, err := d.RemoveSites(name, []string{"C.COM/path"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RemoveApps(name, []string{"ÉDITEUR"}); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct {
		value string
		run   func() error
	}{
		{"https://", func() error { _, _, _, err := d.AddSites(name, []string{"d.com", "https://"}); return err }},
		{"a.com\n6.6.6.6 bank.com", func() error {
			_, _, _, err := d.AddSites(name, []string{"d.com", "a.com\n6.6.6.6 bank.com"})
			return err
		}},
		{"[::1]:80", func() error { _, err := d.RemoveSites(name, []string{"a.com", "[::1]:80"}); return err }},
		{"/", func() error { _, err := d.RemoveSites(name, []string{"a.com", "/"}); return err }},
		{" ", func() error { _, _, _, err := d.AddApps(name, []string{"steam", " "}); return err }},
		{"", func() error { _, err := d.RemoveApps(name, []string{"discord", ""}); return err }},
	} {
		if err := edit.run(); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", edit.value)) {
			t.Errorf("edit with %q returned %v, want an error quoting it", edit.value, err)
		}
	}
	detail, err := d.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detail.Sites, []string{"a.com", "b.com"}) || !reflect.DeepEqual(detail.Apps, []string{"discord", "steam"}) {
		t.Errorf("block holds %v and %v", detail.Sites, detail.Apps)
	}
}
