// Package daemon implements the main loop of Open Turkey's background service.
//
// The daemon runs under systemd and keeps the enforcement layers in place. Every
// five seconds, it checks for changes such as manual edits to /etc/hosts or
// flushed iptables rules and reapplies missing rules. It also terminates blocked
// applications on each pass so a user cannot simply reopen an app while a block
// is active.
//
// The daemon handles SIGTERM and SIGINT to release resources on shutdown.
package daemon

import (
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
)

// Run starts the enforcement loop and runs until shutdown. It opens the default
// database, sets up SIGTERM and SIGINT handling and starts a five-second ticker.
// After one immediate check, the main loop waits for ticks or signals.
func Run() error {
	// Open the database containing active blocks. The db package sets the
	// default path under /var/lib/open-turkey/.
	database, err := db.OpenDB(db.DefaultDBPath)
	if err != nil {
		return err
	}
	defer database.Close()

	// Receive OS signals on a channel. Stopping the service through systemd
	// sends SIGTERM. Pressing Ctrl+C during manual testing sends SIGINT.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)

	// Check every five seconds to keep the interval during which a block might
	// be missing short.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	log.Println("daemon: starting the Open Turkey enforcement loop")

	e := newEnforcer()

	// Apply rules at startup without waiting for the first tick.
	if err := e.enforce(database); err != nil {
		// Log errors and keep the daemon running so the next pass can retry.
		log.Printf("daemon: initial enforcement check failed: %v", err)
	}

	// Wait for the next enforcement tick or an OS shutdown signal.
	for {
		select {
		case <-ticker.C:
			// Run a full check every five seconds. Log failures and keep going.
			if err := e.enforce(database); err != nil {
				log.Printf("daemon: enforcement check failed: %v", err)
			}

		case sig := <-sigChan:
			// Log the shutdown signal and return cleanly.
			log.Printf("daemon: received signal %v, shutting down...", sig)
			return nil
		}
	}
}

type enforcerOps struct {
	isHostsApplied           func([]string) bool
	applyHosts               func([]string) error
	removeHosts              func() error
	isFirewallApplied        func() bool
	applyFirewall            func([]string) error
	removeFirewall           func() error
	isBrowserPoliciesApplied func([]string) bool
	applyBrowserPolicies     func([]string) error
	removeBrowserPolicies    func() error
	killBlocked              func([]string) (int, error)
}

// enforcer tracks whether /etc/hosts and iptables still need idle cleanup so
// consecutive idle ticks avoid redundant /etc/hosts I/O and iptables forks,
// while still calling RemoveBrowserPolicies (which is already a fast no-op
// when clean) so a failed removal after a short start/stop cycle is retried.
type enforcer struct {
	ops           enforcerOps
	hostsDirty    bool
	firewallDirty bool
}

func newEnforcer() *enforcer {
	return &enforcer{
		ops: enforcerOps{
			isHostsApplied:           blocker.IsHostsApplied,
			applyHosts:               blocker.ApplyHosts,
			removeHosts:              blocker.RemoveHosts,
			isFirewallApplied:        blocker.IsFirewallApplied,
			applyFirewall:            blocker.ApplyFirewall,
			removeFirewall:           blocker.RemoveFirewall,
			isBrowserPoliciesApplied: blocker.IsBrowserPoliciesApplied,
			applyBrowserPolicies:     blocker.ApplyBrowserPolicies,
			removeBrowserPolicies:    blocker.RemoveBrowserPolicies,
			killBlocked:              blocker.KillBlocked,
		},
		// Assume layers may need cleanup on the first pass after startup.
		hostsDirty:    true,
		firewallDirty: true,
	}
}

// enforce runs one check and restores each layer as needed. It checks iptables
// rules, 0.0.0.0 mappings in /etc/hosts, browser policies and running blocked
// processes.
//
// Each layer is checked independently. For example, a firewall error should not
// prevent enforcement through /etc/hosts.
func (e *enforcer) enforce(database *db.DB) error {
	// Fetch active state plus deduplicated domains and apps without N+1 queries.
	hasActive, domains, apps, err := database.GetActiveEnforcement()
	if err != nil {
		return err
	}

	// With no active blocks, clear /etc/hosts and iptables once (retrying on
	// error) and let RemoveBrowserPolicies retry any pending cleanup.
	if !hasActive {
		if e.hostsDirty {
			if err := e.ops.removeHosts(); err != nil {
				log.Printf("daemon: could not clear /etc/hosts: %v", err)
			} else {
				e.hostsDirty = false
			}
		}
		if e.firewallDirty {
			if err := e.ops.removeFirewall(); err != nil {
				log.Printf("daemon: could not clear firewall rules: %v", err)
			} else {
				e.firewallDirty = false
			}
		}
		if err := e.ops.removeBrowserPolicies(); err != nil {
			log.Printf("daemon: could not clear browser policies: %v", err)
		}
		return nil
	}

	// Active blocks are present, so /etc/hosts and iptables must be cleaned once
	// they stop.
	e.hostsDirty = true
	e.firewallDirty = true

	// Layer 1. Restore missing iptables rules before writing /etc/hosts so
	// fresh DNS lookups are not poisoned by 0.0.0.0 host mappings.
	if !e.ops.isFirewallApplied() {
		log.Println("daemon: firewall rules missing, reapplying rules")
		if err := e.ops.applyFirewall(domains); err != nil {
			log.Printf("daemon: could not apply firewall rules: %v", err)
		}
	}

	// Layer 2. Restore any missing 0.0.0.0 mappings in /etc/hosts, including
	// entries removed by hand.
	if !e.ops.isHostsApplied(domains) {
		log.Println("daemon: /etc/hosts is out of date, reapplying entries")
		if err := e.ops.applyHosts(domains); err != nil {
			// Log the error and continue checking the other layers.
			log.Printf("daemon: could not update /etc/hosts: %v", err)
		}
	}

	// Layer 3. Check browser policies, which still restrict access when the
	// browser uses an alternative DNS resolver.
	if !e.ops.isBrowserPoliciesApplied(domains) {
		log.Println("daemon: browser policies are out of date, reapplying policies")
		if err := e.ops.applyBrowserPolicies(domains); err != nil {
			log.Printf("daemon: could not apply browser policies: %v", err)
		}
	}

	// Layer 4. Find and terminate blocked desktop processes, such as games and
	// social media apps.
	if len(apps) > 0 {
		killed, err := e.ops.killBlocked(apps)
		if err != nil {
			log.Printf("daemon: could not terminate blocked processes: %v", err)
		}
		if killed > 0 {
			log.Printf("daemon: terminated %d blocked processes", killed)
		}
	}

	return nil
}
