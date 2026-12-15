// Maintenance utility that normalizes domains already stored in the database.
// For example, "https://polymarket.com/" becomes "polymarket.com". The add-site
// command already normalizes new domains.
//
// Every enforcement layer normalizes domains again before it applies or checks
// them, so a normalized domain blocks the same host as before. Running blocks
// therefore need no refresh.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/brunodcdo/open-turkey/internal/blocker"
	"github.com/brunodcdo/open-turkey/internal/db"
)

// main exits with status 1 only after run returns, so the deferred Close in
// run always closes the database first.
func main() {
	if err := run(db.DefaultDBPath, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run normalizes the unlocked blocks and warns once for each locked block. The
// warning does not suggest unlock, which would also stop the block.
func run(dbPath string, stdout, stderr io.Writer) error {
	database, err := db.OpenDB(dbPath)
	if err != nil {
		return err
	}
	defer database.Close()

	updated, skipped, err := database.NormalizeSiteDomains(blocker.NormalizeDomain)
	if err != nil {
		return err
	}

	for _, name := range skipped {
		fmt.Fprintf(stderr, "Warning: block '%s' is locked, so its sites were left as saved. They are still blocked. Run fix-domains again after the block ends.\n", name)
	}
	fmt.Fprintf(stdout, "Sites normalized: %d. Locked blocks skipped: %d.\n", updated, len(skipped))
	return nil
}
