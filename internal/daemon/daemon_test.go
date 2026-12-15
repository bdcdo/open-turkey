package daemon

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/db"
)

func newTestDB(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.OpenDB(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func TestEnforcerIdleSkipsRedundantHostsAndFirewallCleanup(t *testing.T) {
	database := newTestDB(t)

	var removeHostsCalls, removeFirewallCalls, removeBrowserCalls int
	e := &enforcer{
		ops: enforcerOps{
			removeHosts:           func() error { removeHostsCalls++; return nil },
			removeFirewall:        func() error { removeFirewallCalls++; return nil },
			removeBrowserPolicies: func() error { removeBrowserCalls++; return nil },
		},
		hostsDirty:    true,
		firewallDirty: true,
	}

	// First idle pass cleans hosts and firewall once; subsequent idle passes
	// skip them while still letting RemoveBrowserPolicies retry pending state.
	for i := 0; i < 5; i++ {
		if err := e.enforce(database); err != nil {
			t.Fatalf("enforce pass %d error: %v", i, err)
		}
	}

	if removeHostsCalls != 1 || removeFirewallCalls != 1 || removeBrowserCalls != 5 {
		t.Fatalf("got hosts=%d fw=%d browser=%d, want 1, 1, 5",
			removeHostsCalls, removeFirewallCalls, removeBrowserCalls)
	}
}

func TestEnforcerRetriesFailedIdleLayer(t *testing.T) {
	database := newTestDB(t)

	var removeHostsCalls, removeFirewallCalls int
	failHosts := true

	e := &enforcer{
		ops: enforcerOps{
			removeHosts: func() error {
				removeHostsCalls++
				if failHosts {
					return errors.New("busy")
				}
				return nil
			},
			removeFirewall:        func() error { removeFirewallCalls++; return nil },
			removeBrowserPolicies: func() error { return nil },
		},
		hostsDirty:    true,
		firewallDirty: true,
	}

	// Pass 1: hosts removal fails, firewall succeeds.
	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}
	// Pass 2: only hosts removal is retried and succeeds.
	failHosts = false
	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}
	// Pass 3: both clean, zero calls.
	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}

	if removeHostsCalls != 2 || removeFirewallCalls != 1 {
		t.Fatalf("got hosts=%d fw=%d, want 2, 1", removeHostsCalls, removeFirewallCalls)
	}
}

func TestEnforcerAppliesFirewallBeforeHostsAndCleansOnDeactivate(t *testing.T) {
	database := newTestDB(t)
	if err := database.CreateBlock("social"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.AddSites("social", []string{"example.com", "reddit.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.AddApps("social", []string{"discord"}); err != nil {
		t.Fatal(err)
	}
	if err := database.ActivateBlock("social", false, 0); err != nil {
		t.Fatal(err)
	}

	var order []string
	var removeHostsCalls, removeFirewallCalls int
	e := &enforcer{
		ops: enforcerOps{
			isFirewallApplied:        func() bool { return false },
			applyFirewall:            func(d []string) error { order = append(order, "firewall"); return nil },
			isHostsApplied:           func(d []string) bool { return false },
			applyHosts:               func(d []string) error { order = append(order, "hosts"); return nil },
			isBrowserPoliciesApplied: func(d []string) bool { return false },
			applyBrowserPolicies:     func(d []string) error { order = append(order, "browser"); return nil },
			killBlocked:              func(a []string) (int, error) { order = append(order, "kill"); return 0, nil },
			removeHosts:              func() error { removeHostsCalls++; return nil },
			removeFirewall:           func() error { removeFirewallCalls++; return nil },
			removeBrowserPolicies:    func() error { return nil },
		},
		hostsDirty:    true,
		firewallDirty: true,
	}

	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"firewall", "hosts", "browser", "kill"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("apply order = %v, want %v", order, wantOrder)
	}

	// Deactivate block: next pass cleans hosts and firewall once, following
	// pass skips them while idle.
	if err := database.StopBlock("social"); err != nil {
		t.Fatal(err)
	}
	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}
	if removeHostsCalls != 1 || removeFirewallCalls != 1 {
		t.Fatalf("expected 1 hosts and 1 firewall removal on transition to idle, got %d, %d",
			removeHostsCalls, removeFirewallCalls)
	}
	if err := e.enforce(database); err != nil {
		t.Fatal(err)
	}
	if removeHostsCalls != 1 || removeFirewallCalls != 1 {
		t.Fatalf("expected 0 extra hosts/firewall removals while idle, got %d, %d",
			removeHostsCalls, removeFirewallCalls)
	}
}
