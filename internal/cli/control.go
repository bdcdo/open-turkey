// These commands control the life cycle of a block.
//
//	open-turkey start <block>    Activate site and app blocking
//	open-turkey stop <block>     Deactivate an unlocked block
//	open-turkey unlock <block>   Complete a typing challenge to deactivate
//	open-turkey status           Show all blocks
//
// How does activation work?
//
// When a user runs "open-turkey start social-media", Open Turkey marks the block
// active in the database and collects the domains and apps from every active
// block. It updates local name resolution in /etc/hosts, filters network
// connections with iptables, sets browser policies for Firefox and
// Chromium-based browsers and terminates blocked processes such as Discord and
// Slack.
//
// Why rebuild all four layers?
//
// The layers are global. For example, one Open Turkey section in /etc/hosts
// lists every blocked domain. Rebuilding it from the complete list on each
// change reduces the risk of inconsistent incremental updates.
//
// What does the lock do?
//
// With --lock, users deliberately make a block harder to disable. The unlock
// command requires them to type a long random string. The hope is that an
// impulse to check Instagram will pass before they finish typing.
package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
	"github.com/brunodcdo/open-turkey/internal/lock"
	"github.com/spf13/cobra"
)

// Activating a block

// startCmd activates a block stored in the database.
//
//	open-turkey start <block> [--lock] [--lock-chars N]
//
// For example, start the same block without a lock, with the default
// 300-character challenge or with a 500-character challenge.
//
//	open-turkey start social-media
//	open-turkey start social-media --lock
//	open-turkey start social-media --lock --lock-chars 500
//
// The --lock flag prevents stop and requires the unlock typing challenge. The
// --lock-chars flag sets the number of random characters, from
// lock.MinLockChars (1) to lock.MaxLockChars (4000), and requires --lock. A
// longer challenge takes more effort.
var startCmd = &cobra.Command{
	Use:   "start <block>",
	Short: "Activate a block",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// Cobra's ExactArgs(1) has already checked that the block name is the
		// only positional argument.
		blockName := args[0]

		// Read --lock and --lock-chars. GetBool and GetInt return the flag value
		// and any error.
		useLock, err := cmd.Flags().GetBool("lock")
		if err != nil {
			return fmt.Errorf("could not read --lock: %w", err)
		}

		challengeLength, err := cmd.Flags().GetInt("lock-chars")
		if err != nil {
			return fmt.Errorf("could not read --lock-chars: %w", err)
		}

		// Without --lock the challenge length stays at zero. ActivateBlock
		// checks the length before saving it.
		lockChars, err := lockCharsToSave(useLock, cmd.Flags().Changed("lock-chars"), challengeLength)
		if err != nil {
			return err
		}

		// Step 1. Open SQLite using the openDB helper from block.go.
		database, err := openDB()
		if err != nil {
			return err
		}
		// Close the connection on return, including error returns.
		defer database.Close()

		// Step 2. Look up the block and verify that it contains sites or apps.
		// Activating an empty block would have no effect.
		detail, err := database.GetBlock(blockName)
		if err != nil {
			return err
		}

		if len(detail.Sites) == 0 && len(detail.Apps) == 0 {
			return fmt.Errorf("block '%s' has no sites or apps. Use 'open-turkey block add-site' or 'open-turkey block add-app' first", blockName)
		}

		// Step 3. Explain why an already active block cannot be activated again.
		if detail.Active {
			return fmt.Errorf("block '%s' is already active", blockName)
		}

		// Step 4. Record activation in the database.
		if err := database.ActivateBlock(blockName, useLock, lockChars); err != nil {
			return err
		}

		// Step 5. Collect domains and apps from all active blocks. The layers
		// are global. If social-media blocks facebook.com and games blocks
		// steam.com, both domains must appear in /etc/hosts, firewall rules and
		// browser policies.
		domains, err := database.GetAllBlockedDomains()
		if err != nil {
			return fmt.Errorf("could not retrieve blocked domains: %w", err)
		}

		apps, err := database.GetAllBlockedApps()
		if err != nil {
			return fmt.Errorf("could not retrieve blocked apps: %w", err)
		}

		// Step 6. Apply four independent layers. Each uses a different
		// mechanism, making them harder to circumvent together.

		// Layer 1. Map blocked domains to the unspecified address 0.0.0.0 in
		// /etc/hosts for programs using local name resolution.
		if err := blocker.ApplyHosts(domains); err != nil {
			return fmt.Errorf("could not apply /etc/hosts entries: %w", err)
		}

		// Layer 2. Use iptables to drop network packets to blocked IP addresses,
		// even for direct connections.
		if err := blocker.ApplyFirewall(domains); err != nil {
			return fmt.Errorf("could not apply firewall rules: %w", err)
		}

		// Layer 3. Set Firefox and Chromium-based browser policies so the
		// browser displays a managed block page. A failure here, such as an
		// invalid Firefox policies.json that Open Turkey refuses to overwrite,
		// is only a warning. The other layers still apply and the daemon
		// retries every five seconds.
		if err := blocker.ApplyBrowserPolicies(domains); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not apply browser policies: %v\n", err)
		}

		// Layer 4. Terminate running blocked apps with SIGKILL (signal 9), which
		// processes cannot catch.
		if len(apps) > 0 {
			blocker.KillBlocked(apps)
		}

		// Step 7. Report successful activation and whether the block is locked.
		if useLock {
			fmt.Printf("Activated block '%s' [LOCKED - %d characters to unlock]\n", blockName, lockChars)
		} else {
			fmt.Printf("Activated block '%s'\n", blockName)
		}

		return nil
	},
}

// Deactivating a block

// stopCmd deactivates an active block.
//
//	open-turkey stop <block>
//
// A block started with --lock rejects stop. The user must run "open-turkey
// unlock <block>" and complete the challenge to discourage impulsive
// deactivation.
//
// After deactivation, rebuild the enforcement layers from the remaining active
// blocks. Clear all layers if no active blocks remain.
var stopCmd = &cobra.Command{
	Use:   "stop <block>",
	Short: "Deactivate a block",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		blockName := args[0]

		// Step 1. Open the database.
		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		// Step 2. Only active blocks can be stopped.
		active, err := database.IsBlockActive(blockName)
		if err != nil {
			return err
		}
		if !active {
			return fmt.Errorf("block '%s' is inactive", blockName)
		}

		// Step 3. Direct users to unlock if the block is locked. This prevents
		// stop from bypassing the typing challenge.
		locked, err := database.IsBlockLocked(blockName)
		if err != nil {
			return err
		}
		if locked {
			return fmt.Errorf("block '%s' is locked. Use 'open-turkey unlock' first", blockName)
		}

		// Step 4. Deactivate the block in the database.
		if err := database.DeactivateBlock(blockName); err != nil {
			return err
		}

		// Step 5. Update the enforcement layers for any remaining blocks or
		// clear them if this was the last one.
		if err := refreshEnforcement(database); err != nil {
			return err
		}

		fmt.Printf("Deactivated block '%s'\n", blockName)
		return nil
	},
}

// Unlocking a block

// unlockCmd deactivates a block started with --lock.
//
//	open-turkey unlock <block>
//
// It runs the typing challenge through unlockBlock.
//
// This is the only CLI command for deactivating a locked block. The task
// deliberately takes time so the impulse to unlock can pass.
var unlockCmd = &cobra.Command{
	Use:   "unlock <block>",
	Short: "Complete a typing challenge to unlock and deactivate a block",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		blockName := args[0]

		// Step 1. Open the database.
		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		// Step 2. Run the challenge and deactivate the block if it succeeds.
		unlocked, err := unlockBlock(database, blockName, os.Stdin, os.Stdout)
		if err != nil {
			return err
		}

		// Step 3. Leave the lock in place if the challenge fails.
		if !unlocked {
			fmt.Println("Unlock failed. The block remains active and locked.")
			os.Exit(1)
		}

		// Step 4. Refresh or clear enforcement just as stop does.
		if err := refreshEnforcement(database); err != nil {
			return err
		}

		fmt.Printf("Unlocked and deactivated block '%s'\n", blockName)
		return nil
	},
}

// Displaying block status

// statusCmd summarizes all blocks in one view so users do not have to inspect
// each block individually.
//
//	open-turkey status
//
// Example output
//
//	=== Open Turkey status ===
//
//	Active blocks:
//	  social-media [LOCKED - 300 characters]
//	  games
//
//	Inactive blocks:
//	  work
//
//	Total: 3 (2 active, 1 inactive)
var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the status of all blocks",
	RunE: func(cmd *cobra.Command, args []string) error {
		// Step 1. Open the database.
		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		// Step 2. ListBlocks retrieves all configured blocks with their site and
		// app counts.
		blocks, err := database.ListBlocks()
		if err != nil {
			return err
		}

		// Tell the user how to create the first block if the list is empty.
		if len(blocks) == 0 {
			fmt.Println("No blocks configured. Create one with 'open-turkey block create'.")
			return nil
		}

		// Step 3. GetBlock supplies the activation state, lock status and
		// challenge length for each block. Sort the display lines into active
		// and inactive lists and mark locked blocks with [LOCKED].
		var activeBlocks []string
		var inactiveBlocks []string

		for _, block := range blocks {
			// Read the complete details, including Active, Locked and LockChars.
			detail, err := database.GetBlock(block.Name)
			if err != nil {
				return err
			}

			if detail.Active {
				// For active blocks, include lock information when applicable.
				if detail.Locked {
					activeBlocks = append(activeBlocks, fmt.Sprintf("  %s [LOCKED - %d characters]", detail.Name, lock.UsableLength(detail.LockChars)))
				} else {
					activeBlocks = append(activeBlocks, fmt.Sprintf("  %s", detail.Name))
				}
			} else {
				inactiveBlocks = append(inactiveBlocks, fmt.Sprintf("  %s", detail.Name))
			}
		}

		// Step 4. Print the formatted report.
		fmt.Println("=== Open Turkey status ===")
		fmt.Println()

		// Active blocks.
		fmt.Println("Active blocks:")
		if len(activeBlocks) == 0 {
			fmt.Println("  (none)")
		} else {
			for _, line := range activeBlocks {
				fmt.Println(line)
			}
		}

		fmt.Println()

		// Inactive blocks.
		fmt.Println("Inactive blocks:")
		if len(inactiveBlocks) == 0 {
			fmt.Println("  (none)")
		} else {
			for _, line := range inactiveBlocks {
				fmt.Println(line)
			}
		}

		fmt.Println()

		// Totals.
		activeCount := len(activeBlocks)
		inactiveCount := len(inactiveBlocks)
		total := activeCount + inactiveCount
		fmt.Printf("Total: %d (%d active, %d inactive)\n", total, activeCount, inactiveCount)

		return nil
	},
}

// Helpers

// lockCharsToSave returns the challenge length that start saves, zero for a
// block without a lock. Rejecting --lock-chars without --lock avoids silently
// ignoring the value.
func lockCharsToSave(useLock, lockCharsSet bool, lockChars int) (int, error) {
	if useLock {
		return lockChars, nil
	}
	if lockCharsSet {
		return 0, fmt.Errorf("--lock-chars requires --lock")
	}
	return 0, nil
}

// unlockBlock runs the typing challenge for an active, locked block and
// deactivates it if the user types the challenge exactly. It returns false and
// leaves the block active and locked after a mismatch.
//
// Versions before the length limits could save any --lock-chars value. Such a
// value must not crash the challenge or make it impossible to complete, and it
// must not release the block either. lock.UsableLength maps it to a valid
// length, and a note tells the user about the change.
func unlockBlock(database *db.DB, blockName string, in io.Reader, out io.Writer) (bool, error) {
	// Only active blocks can be unlocked.
	detail, err := database.GetBlock(blockName)
	if err != nil {
		return false, err
	}
	if !detail.Active {
		return false, fmt.Errorf("block '%s' is inactive", blockName)
	}

	// If the block is already unlocked, the user can simply run stop.
	if !detail.Locked {
		return false, fmt.Errorf("block '%s' is unlocked. Use 'open-turkey stop' to deactivate it", blockName)
	}

	// Use the challenge length saved in lock_chars at activation.
	length := lock.UsableLength(detail.LockChars)
	if length != detail.LockChars {
		fmt.Fprintf(out, "Note: the saved challenge length %d is outside the supported range of %d to %d characters. Using %d characters instead.\n",
			detail.LockChars, lock.MinLockChars, lock.MaxLockChars, length)
	}

	// RunChallenge generates a random string, displays it, reads the user's
	// input and compares each character. It returns true on success.
	success, err := lock.RunChallenge(length, in, out)
	if err != nil {
		return false, fmt.Errorf("could not run the unlock challenge: %w", err)
	}
	if !success {
		return false, nil
	}

	// Deactivate the block after a successful challenge.
	if err := database.DeactivateBlock(blockName); err != nil {
		return false, err
	}
	return true, nil
}

// refreshEnforcement updates blocking after an edit or deactivation. The stop
// and unlock commands share this logic.
//
// If any blocks remain active, rebuild all four layers with their combined
// domains and apps so those blocks continue working. If no blocks remain active,
// clear all layers so Open Turkey no longer blocks any sites or apps.
func refreshEnforcement(database *db.DB) error {
	// Retrieve the domains and apps from the remaining active blocks.
	domains, err := database.GetAllBlockedDomains()
	if err != nil {
		return fmt.Errorf("could not retrieve remaining blocked domains: %w", err)
	}

	apps, err := database.GetAllBlockedApps()
	if err != nil {
		return fmt.Errorf("could not retrieve remaining blocked apps: %w", err)
	}

	// Check whether any blocks are still active.
	activeBlocks, err := database.GetActiveBlocks()
	if err != nil {
		return fmt.Errorf("could not retrieve active blocks: %w", err)
	}

	if len(activeBlocks) > 0 {
		// Rebuild all layers from scratch with the remaining rules.

		if err := blocker.ApplyHosts(domains); err != nil {
			return fmt.Errorf("could not reapply /etc/hosts entries: %w", err)
		}

		if err := blocker.ApplyFirewall(domains); err != nil {
			return fmt.Errorf("could not reapply firewall rules: %w", err)
		}

		// As in start, a browser policy failure is only a warning.
		if err := blocker.ApplyBrowserPolicies(domains); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not reapply browser policies: %v\n", err)
		}

		// Terminate processes for apps that are still blocked.
		if len(apps) > 0 {
			blocker.KillBlocked(apps)
		}
	} else {
		// No blocks remain active. Clear all enforcement layers.

		if err := blocker.RemoveHosts(); err != nil {
			return fmt.Errorf("could not remove /etc/hosts entries: %w", err)
		}

		if err := blocker.RemoveFirewall(); err != nil {
			return fmt.Errorf("could not remove firewall rules: %w", err)
		}

		// The blocks are already inactive, so report a browser policy failure
		// as a warning. The daemon retries the removal every five seconds.
		if err := blocker.RemoveBrowserPolicies(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not remove browser policies: %v\n", err)
		}
	}

	return nil
}

// Registering commands and flags

// Go calls init automatically when it loads the package. Register the top-level
// commands under rootCmd to make them available as "open-turkey start",
// "open-turkey stop", "open-turkey unlock" and "open-turkey status". Cobra also
// needs the start flags registered before execution.
func init() {
	// Register the start flags. BoolP and IntP would also allow single-letter
	// aliases. These flags use only long names.
	startCmd.Flags().Bool("lock", false, "Lock the block (requires a typing challenge to unlock)")
	startCmd.Flags().Int("lock-chars", lock.DefaultLockChars, fmt.Sprintf("Number of characters in the unlock challenge (%d-%d, requires --lock)", lock.MinLockChars, lock.MaxLockChars))

	// Register the commands as children of the root command.
	rootCmd.AddCommand(startCmd)
	rootCmd.AddCommand(stopCmd)
	rootCmd.AddCommand(unlockCmd)
	rootCmd.AddCommand(statusCmd)
}
