// Maintenance utility that normalizes domains already stored in the database.
// For example, "https://polymarket.com/" becomes "polymarket.com". The add-site
// command already normalizes new domains.
//
// Every enforcement layer normalizes domains again before it applies or checks
// them, so a normalized domain blocks the same host as before. A site whose
// normalized domain is already in its block is deleted instead of repeated,
// and a site that names no host, which every layer skips, is deleted and
// reported. Running blocks therefore need no refresh.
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

// run normalizes the unlocked blocks and warns for each site deleted because
// it names no host, each block that this stopped and each locked block. The
// last warning does not suggest unlock, which would also stop the block.
func run(dbPath string, stdout, stderr io.Writer) error {
	database, err := db.OpenDB(dbPath)
	if err != nil {
		return err
	}
	defer database.Close()

	report, err := database.NormalizeSiteDomains(blocker.NormalizeDomain)
	if err != nil {
		return err
	}

	for _, site := range report.Invalid {
		fmt.Fprintf(stderr, "Warning: removed site %q from block '%s'. It names no host, so it blocked nothing.\n", site.Domain, site.Block)
	}
	for _, name := range report.Stopped {
		fmt.Fprintf(stderr, "Warning: stopped block '%s', which had no other sites or apps.\n", name)
	}
	for _, name := range report.Skipped {
		fmt.Fprintf(stderr, "Warning: block '%s' is locked, so its sites were left as saved and block what they blocked before. Run fix-domains again after the block ends.\n", name)
	}
	fmt.Fprintf(stdout, "Sites normalized: %d. Repeated sites removed: %d. Invalid sites removed: %d. Locked blocks skipped: %d.\n",
		report.Updated, report.Merged, len(report.Invalid), len(report.Skipped))
	return nil
}
