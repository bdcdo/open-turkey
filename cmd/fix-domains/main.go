// One-off utility to normalize domains already stored in the database.
// For example, "https://polymarket.com/" becomes "polymarket.com".
package main

import (
	"fmt"
	"os"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
)

// main exits with status 1 only after run returns, so the deferred Close in
// run always closes the database first.
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Domains normalized successfully.")
}

func run() error {
	database, err := db.OpenDB(db.DefaultDBPath)
	if err != nil {
		return fmt.Errorf("Could not open the database: %w", err)
	}
	defer database.Close()

	sites, err := database.GetAllSitesRaw()
	if err != nil {
		return fmt.Errorf("Could not retrieve sites: %w", err)
	}

	for _, s := range sites {
		normalized := blocker.NormalizeDomain(s.Domain)
		if normalized != s.Domain {
			fmt.Printf("Normalizing '%s' → '%s'\n", s.Domain, normalized)
			if err := database.UpdateSiteDomain(s.ID, normalized); err != nil {
				return fmt.Errorf("Could not update site %d: %w", s.ID, err)
			}
		}
	}
	return nil
}
