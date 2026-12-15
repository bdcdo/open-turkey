// These commands manage Open Turkey blocks. A block groups sites and apps under
// one name. For example, social-media might contain the domains facebook.com and
// instagram.com and the processes discord and telegram.
//
// Each command opens the database with openDB, calls the corresponding db method
// and displays the result or error. All commands live under "open-turkey block".
//
//	open-turkey block create <name>
//	open-turkey block add-site <block> <domain>...
//	open-turkey block remove-site <block> <domain>...
//	open-turkey block add-app <block> <process>...
//	open-turkey block remove-app <block> <process>...
//	open-turkey block list
//	open-turkey block info <name>
//	open-turkey block remove <name>
package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
	"github.com/brunodcdo/open-turkey/internal/lock"
	"github.com/spf13/cobra"
)

// Database helper

// openDB opens the SQLite connection. SQLite can create a database file, but its
// parent directory must already exist, so create it with os.MkdirAll first. The
// db package owns DefaultDBPath. A configurable path, for example a CLI flag,
// could replace that constant here.
func openDB() (*db.DB, error) {
	// filepath.Dir extracts the parent directory. For example,
	// /var/lib/open-turkey/open-turkey.db becomes /var/lib/open-turkey.
	dir := filepath.Dir(db.DefaultDBPath)

	// MkdirAll creates missing parents and leaves existing directories alone.
	// Mode 0755 gives the owner read, write and execute access and everyone else
	// read and execute access.
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("could not create database directory '%s': %w", dir, err)
	}

	return db.OpenDB(db.DefaultDBPath)
}

// Parent command — block

// blockCmd groups the block subcommands. Running "open-turkey block" by itself
// displays Cobra's help automatically.
var blockCmd = &cobra.Command{
	Use:   "block",
	Short: "Manage website and app blocks",
}

// Subcommand — block create

// blockCreateCmd creates a block with a unique name. The database rejects
// duplicates.
//
//	open-turkey block create social-media
var blockCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create a new block",
	// ExactArgs(1) tells Cobra to report an error if the user supplies zero or
	// more than one argument.
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		// The first argument holds the block name.
		name := args[0]

		// Open the database.
		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		// Defer closing the database until the function returns, including error
		// returns.
		defer database.Close()

		// Ask the db package to create the block.
		if err := database.CreateBlock(name); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Created block '%s'.\n", name)
	},
}

// Subcommand — block add-site

// blockAddSiteCmd adds one or more domains to an existing block. The first
// argument names the block and the remaining arguments list the domains.
//
//	open-turkey block add-site social-media facebook.com instagram.com
var blockAddSiteCmd = &cobra.Command{
	Use:   "add-site <block> <domain>...",
	Short: "Add sites to a block",
	// MinimumNArgs(2) requires a block name and at least one domain.
	Args: cobra.MinimumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		// The first argument names the block.
		name := args[0]
		// The slice args[1:] contains all arguments from the second one onward.
		// Normalize each domain before storing it so the database uses a
		// consistent format.
		domains := make([]string, len(args[1:]))
		for i, d := range args[1:] {
			domains[i] = blocker.NormalizeDomain(d)
		}

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		if err := database.AddSites(name, domains); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		active, err := database.IsBlockActive(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if active {
			if err := refreshEnforcement(database); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		}

		fmt.Printf("Added sites to block '%s'.\n", name)
	},
}

// Subcommand — block remove-site

// blockRemoveSiteCmd removes one or more domains from an existing block.
//
//	open-turkey block remove-site social-media facebook.com instagram.com
var blockRemoveSiteCmd = &cobra.Command{
	Use:   "remove-site <block> <domain>...",
	Short: "Remove sites from a block",
	Args:  cobra.MinimumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]
		// Normalize each domain to match the stored value.
		domains := make([]string, len(args[1:]))
		for i, d := range args[1:] {
			domains[i] = blocker.NormalizeDomain(d)
		}

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		if err := database.RemoveSites(name, domains); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		active, err := database.IsBlockActive(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if active {
			// Deactivate empty blocks so no block stays active without rules.
			// This also clears the enforcement layers if no other blocks remain
			// active.
			detail, err := database.GetBlock(name)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			if len(detail.Sites) == 0 && len(detail.Apps) == 0 {
				if err := database.DeactivateBlock(name); err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
			}

			if err := refreshEnforcement(database); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		}

		fmt.Printf("Removed sites from block '%s'.\n", name)
	},
}

// Subcommand — block add-app

// blockAddAppCmd adds one or more process names to an existing block. The block
// name comes first, followed by the process names.
//
//	open-turkey block add-app social-media discord telegram
var blockAddAppCmd = &cobra.Command{
	Use:   "add-app <block> <process>...",
	Short: "Add apps to a block",
	// Like add-site, this requires a block name and at least one process.
	Args: cobra.MinimumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]
		// Process names to block, for example "discord" and "telegram".
		processNames := args[1:]

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		if err := database.AddApps(name, processNames); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		active, err := database.IsBlockActive(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if active {
			if err := refreshEnforcement(database); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		}

		fmt.Printf("Added apps to block '%s'.\n", name)
	},
}

// Subcommand — block remove-app

// blockRemoveAppCmd removes one or more process names from an existing block.
//
//	open-turkey block remove-app social-media discord telegram
var blockRemoveAppCmd = &cobra.Command{
	Use:   "remove-app <block> <process>...",
	Short: "Remove apps from a block",
	Args:  cobra.MinimumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]
		processNames := args[1:]

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		if err := database.RemoveApps(name, processNames); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		active, err := database.IsBlockActive(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if active {
			detail, err := database.GetBlock(name)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			if len(detail.Sites) == 0 && len(detail.Apps) == 0 {
				if err := database.DeactivateBlock(name); err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
			}

			if err := refreshEnforcement(database); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		}

		fmt.Printf("Removed apps from block '%s'.\n", name)
	},
}

// Subcommand — block list

// blockListCmd shows all blocks in a table with their names, site and app counts
// and creation dates.
//
//	open-turkey block list
var blockListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all blocks",
	Run: func(cmd *cobra.Command, args []string) {
		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		// ListBlocks returns a slice of blocks with counts.
		blocks, err := database.ListBlocks()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		// Explain why the table is empty when no blocks exist.
		if len(blocks) == 0 {
			fmt.Println("No blocks configured.")
			return
		}

		// Print the header. The %-20s and %-6s formats left-align text in
		// columns 20 and 6 characters wide to keep the table aligned.
		fmt.Printf("%-20s %-6s %-6s %s\n", "BLOCK", "SITES", "APPS", "CREATED AT")

		// Print one row per block.
		for _, b := range blocks {
			// Use %-20s for the left-aligned name, %-6d for each left-aligned
			// integer and %s for the creation date.
			fmt.Printf("%-20s %-6d %-6d %s\n", b.Name, b.SiteCount, b.AppCount, b.CreatedAt)
		}
	},
}

// Subcommand — block info

// blockInfoCmd shows a block's name, creation date, activation status and full
// lists of blocked sites and apps.
//
//	open-turkey block info social-media
var blockInfoCmd = &cobra.Command{
	Use:   "info <name>",
	Short: "Show block details",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		// GetBlock returns a pointer to a complete BlockDetail.
		block, err := database.GetBlock(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		// Show the basic block information.
		fmt.Printf("Block: %s\n", block.Name)
		fmt.Printf("Created at: %s\n", block.CreatedAt)

		// Active and Locked determine the status line. A block can be inactive
		// (absent from active_blocks), active without a lock or active and
		// locked with a typing challenge.
		if block.Active {
			if block.Locked {
				// Show the challenge length so the user knows how much typing it
				// takes to unlock the block.
				fmt.Printf("Status: Active (locked - %d characters)\n", lock.UsableLength(block.LockChars))
			} else {
				fmt.Printf("Status: Active\n")
			}
		} else {
			fmt.Printf("Status: Inactive\n")
		}

		// Separate the list of blocked sites with a blank line for readability.
		fmt.Println()
		if len(block.Sites) > 0 {
			fmt.Println("Blocked sites:")
			for _, site := range block.Sites {
				fmt.Printf("  - %s\n", site)
			}
		} else {
			fmt.Println("Blocked sites: none")
		}

		// Show the list of blocked apps.
		fmt.Println()
		if len(block.Apps) > 0 {
			fmt.Println("Blocked apps:")
			for _, app := range block.Apps {
				fmt.Printf("  - %s\n", app)
			}
		} else {
			fmt.Println("Blocked apps: none")
		}
	},
}

// Subcommand — block remove

// blockRemoveCmd removes a block by name. The database layer refuses to remove
// an active block until the user deactivates it.
//
//	open-turkey block remove social-media
var blockRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove a block",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]

		database, err := openDB()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		defer database.Close()

		if err := database.RemoveBlock(name); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Removed block '%s'.\n", name)
	},
}

// Command registration

// Go calls init automatically when it loads the package. Register the
// subcommands in Cobra's command tree here. Registration order does not matter
// because Cobra organizes the tree internally.
//
//	open-turkey (rootCmd)
//	└── block (blockCmd)
//	    ├── create      (blockCreateCmd)
//	    ├── add-site    (blockAddSiteCmd)
//	    ├── remove-site (blockRemoveSiteCmd)
//	    ├── add-app     (blockAddAppCmd)
//	    ├── remove-app  (blockRemoveAppCmd)
//	    ├── list        (blockListCmd)
//	    ├── info        (blockInfoCmd)
//	    └── remove      (blockRemoveCmd)
func init() {
	// Register block under the root command.
	rootCmd.AddCommand(blockCmd)

	// Register all block subcommands.
	blockCmd.AddCommand(blockCreateCmd)
	blockCmd.AddCommand(blockAddSiteCmd)
	blockCmd.AddCommand(blockRemoveSiteCmd)
	blockCmd.AddCommand(blockAddAppCmd)
	blockCmd.AddCommand(blockRemoveAppCmd)
	blockCmd.AddCommand(blockListCmd)
	blockCmd.AddCommand(blockInfoCmd)
	blockCmd.AddCommand(blockRemoveCmd)
}
