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
	"strings"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
	"github.com/brunodcdo/open-turkey/internal/lock"
	"github.com/spf13/cobra"
)

// Database helper

// dbPath is the database the commands open. The db package owns
// DefaultDBPath. Tests point dbPath at a temporary file.
var dbPath = db.DefaultDBPath

// openDB opens the SQLite connection. SQLite can create a database file, but its
// parent directory must already exist, so create it with os.MkdirAll first.
func openDB() (*db.DB, error) {
	// filepath.Dir extracts the parent directory. For example,
	// /var/lib/open-turkey/open-turkey.db becomes /var/lib/open-turkey.
	dir := filepath.Dir(dbPath)

	// MkdirAll creates missing parents and leaves existing directories alone.
	// Mode 0755 gives the owner read, write and execute access and everyone else
	// read and execute access.
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("could not create database directory '%s': %w", dir, err)
	}

	return db.OpenDB(dbPath)
}

// editBlock opens the database, runs one edit of a block's sites or apps and,
// if the block was active, refreshes enforcement so the change takes effect.
// The db edit methods check the lock and, for a removal that empties an active
// block, deactivate it in their own transaction.
func editBlock(edit func(*db.DB) (active bool, err error)) error {
	database, err := openDB()
	if err != nil {
		return err
	}
	defer database.Close()

	active, err := edit(database)
	if err != nil {
		return err
	}
	if active {
		return refreshEnforcement(database)
	}
	return nil
}

// ruleArgs turns the site or app arguments of an edit into the values to
// save or remove. It applies normalize to each argument and drops repeats, so
// a value given twice is added or removed once. It rejects an argument that
// is blank after normalization, such as "https://", because no enforcement
// layer could block it. The error names that argument.
func ruleArgs(args []string, kind string, normalize func(string) string) ([]string, error) {
	values := make([]string, 0, len(args))
	seen := make(map[string]bool, len(args))
	for _, arg := range args {
		value := normalize(arg)
		if value == "" {
			return nil, fmt.Errorf("invalid %s %q: it names nothing to block", kind, arg)
		}
		if !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values, nil
}

// siteArgs normalizes domains to the format the database stores.
func siteArgs(args []string) ([]string, error) {
	return ruleArgs(args, "domain", blocker.NormalizeDomain)
}

// appArgs saves process names in lowercase, as the process layer compares
// them, without the spaces around them, which no process name has.
func appArgs(args []string) ([]string, error) {
	return ruleArgs(args, "process name", func(name string) string {
		return strings.ToLower(strings.TrimSpace(name))
	})
}

// printAdded reports how many values an add command saved and lists those the
// block already had.
func printAdded(kind, block string, requested, existing []string) {
	fmt.Printf("%s added to block '%s': %d.\n", kind, block, len(requested)-len(existing))
	if len(existing) > 0 {
		fmt.Printf("Already in the block: %s.\n", strings.Join(existing, ", "))
	}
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
	RunE: func(cmd *cobra.Command, args []string) error {
		// The first argument holds the block name.
		name := args[0]

		// Open the database.
		database, err := openDB()
		if err != nil {
			return err
		}
		// Defer closing the database until the function returns, including error
		// returns.
		defer database.Close()

		// Ask the db package to create the block.
		if err := database.CreateBlock(name); err != nil {
			return err
		}

		fmt.Printf("Created block '%s'.\n", name)
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		// The first argument names the block.
		name := args[0]
		// The slice args[1:] contains all arguments from the second one onward.
		// Normalize each domain before storing it so the database uses a
		// consistent format.
		domains, err := siteArgs(args[1:])
		if err != nil {
			return err
		}

		var existing []string
		if err := editBlock(func(d *db.DB) (active bool, err error) {
			existing, active, err = d.AddSites(name, domains)
			return active, err
		}); err != nil {
			return err
		}

		printAdded("Sites", name, domains, existing)
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		// Normalize each domain to match the stored value.
		domains, err := siteArgs(args[1:])
		if err != nil {
			return err
		}

		if err := editBlock(func(d *db.DB) (bool, error) { return d.RemoveSites(name, domains) }); err != nil {
			return err
		}

		fmt.Printf("Removed sites from block '%s'.\n", name)
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		// Process names to block, for example "discord" and "telegram".
		processNames, err := appArgs(args[1:])
		if err != nil {
			return err
		}

		var existing []string
		if err := editBlock(func(d *db.DB) (active bool, err error) {
			existing, active, err = d.AddApps(name, processNames)
			return active, err
		}); err != nil {
			return err
		}

		printAdded("Apps", name, processNames, existing)
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		processNames, err := appArgs(args[1:])
		if err != nil {
			return err
		}

		if err := editBlock(func(d *db.DB) (bool, error) { return d.RemoveApps(name, processNames) }); err != nil {
			return err
		}

		fmt.Printf("Removed apps from block '%s'.\n", name)
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		// ListBlocks returns a slice of blocks with counts.
		blocks, err := database.ListBlocks()
		if err != nil {
			return err
		}

		// Explain why the table is empty when no blocks exist.
		if len(blocks) == 0 {
			fmt.Println("No blocks configured.")
			return nil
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
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]

		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		// GetBlock returns a pointer to a complete BlockDetail.
		block, err := database.GetBlock(name)
		if err != nil {
			return err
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
		return nil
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
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]

		database, err := openDB()
		if err != nil {
			return err
		}
		defer database.Close()

		if err := database.RemoveBlock(name); err != nil {
			return err
		}

		fmt.Printf("Removed block '%s'.\n", name)
		return nil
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
