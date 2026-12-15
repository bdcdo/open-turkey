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

	// Apply rules at startup without waiting for the first tick.
	if err := enforce(database); err != nil {
		// Log errors and keep the daemon running so the next pass can retry.
		log.Printf("daemon: initial enforcement check failed: %v", err)
	}

	// Wait for the next enforcement tick or an OS shutdown signal.
	for {
		select {
		case <-ticker.C:
			// Run a full check every five seconds. Log failures and keep going.
			if err := enforce(database); err != nil {
				log.Printf("daemon: enforcement check failed: %v", err)
			}

		case sig := <-sigChan:
			// Log the shutdown signal and return cleanly.
			log.Printf("daemon: received signal %v, shutting down...", sig)
			return nil
		}
	}
}

// enforce runs one check and restores each layer as needed. It checks the
// 0.0.0.0 mappings in /etc/hosts, iptables rules restricting network access and
// browser policies restricting website access. It also terminates running apps
// that match blocked processes.
//
// Each layer is checked independently. For example, a firewall error should not
// prevent enforcement through /etc/hosts.
func enforce(database *db.DB) error {
	// Read all blocks currently marked active in the database.
	activeBlocks, err := database.GetActiveBlocks()
	if err != nil {
		return err
	}

	// With no active blocks, clear the layers to avoid leaving stale rules
	// behind.
	if len(activeBlocks) == 0 {
		// Remove each layer independently.
		blocker.RemoveHosts()
		blocker.RemoveFirewall()
		blocker.RemoveBrowserPolicies()
		return nil
	}

	// Combine all active domains and apps. For example, social-media and games
	// can both be active at the same time.
	var domains []string
	var apps []string

	for _, block := range activeBlocks {
		domains = append(domains, block.Sites...)
		apps = append(apps, block.Apps...)
	}

	// Layer 1. Restore any missing 0.0.0.0 mappings in /etc/hosts, including
	// entries removed by hand.
	if !blocker.IsHostsApplied(domains) {
		log.Println("daemon: /etc/hosts is out of date, reapplying entries")
		if err := blocker.ApplyHosts(domains); err != nil {
			// Log the error and continue checking the other layers.
			log.Printf("daemon: could not update /etc/hosts: %v", err)
		}
	}

	// Layer 2. Restore missing iptables rules, for example after an "iptables
	// -F" flush.
	if !blocker.IsFirewallApplied() {
		log.Println("daemon: firewall rules missing, reapplying rules")
		if err := blocker.ApplyFirewall(domains); err != nil {
			log.Printf("daemon: could not apply firewall rules: %v", err)
		}
	}

	// Layer 3. Check browser policies, which still restrict access when the
	// browser uses an alternative DNS resolver.
	if !blocker.IsBrowserPoliciesApplied(domains) {
		log.Println("daemon: browser policies are out of date, reapplying policies")
		if err := blocker.ApplyBrowserPolicies(domains); err != nil {
			log.Printf("daemon: could not apply browser policies: %v", err)
		}
	}

	// Layer 4. Find and terminate blocked desktop processes, such as games and
	// social media apps.
	if len(apps) > 0 {
		killed, err := blocker.KillBlocked(apps)
		if err != nil {
			log.Printf("daemon: could not terminate blocked processes: %v", err)
		}
		if killed > 0 {
			log.Printf("daemon: terminated %d blocked processes", killed)
		}
	}

	return nil
}
