// Package db provides SQLite access for Open Turkey.
//
// The modernc.org/sqlite driver is written entirely in Go. It needs neither CGo
// nor system C libraries, which simplifies cross-compilation and distribution of
// the binary.
package db

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/brunodcdo/open-turkey/internal/lock"

	// Import the pure Go SQLite driver for its side effect. The blank identifier
	// is the conventional way to let a package register its SQL driver without
	// calling its functions directly.
	_ "modernc.org/sqlite"
)

// DefaultDBPath stores the database under /var/lib, the standard Linux location
// for persistent application data under the Filesystem Hierarchy Standard (FHS).
const DefaultDBPath = "/var/lib/open-turkey/open-turkey.db"

// Types shared by the database and the application

// DB wraps the connection to control which operations callers can perform and
// keep the public interface small.
type DB struct {
	conn *sql.DB
}

// Block represents a row in the block list. SiteCount and AppCount let callers
// display totals without loading all domains and apps.
type Block struct {
	ID        int
	Name      string
	SiteCount int
	AppCount  int
	CreatedAt string
}

// BlockDetail holds all the information about one block, including the full
// lists of blocked sites and apps.
type BlockDetail struct {
	ID        int
	Name      string
	Sites     []string
	Apps      []string
	Active    bool
	Locked    bool
	LockChars int
	CreatedAt string
}

// ActiveBlockDetail tells the daemon what to enforce for one active block.
type ActiveBlockDetail struct {
	BlockName string
	Sites     []string
	Apps      []string
	Locked    bool
	LockChars int
}

// Database schema

// migrations defines the tables in a single SQL string.
//
// The central blocks table requires a unique name to prevent duplicates. The
// sites and apps tables associate domains and process names with a block. ON
// DELETE CASCADE removes both sets of rows when the parent block is deleted.
//
// The active_blocks table records current activations. The locked flag restricts
// deactivation. The lock_chars field sets the number of random characters to
// type before unlocking, giving users time to reconsider. A unique block_id
// prevents duplicate activations.
const migrations = `
CREATE TABLE IF NOT EXISTS blocks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT UNIQUE NOT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sites (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    block_id INTEGER NOT NULL,
    domain   TEXT NOT NULL,
    FOREIGN KEY (block_id) REFERENCES blocks(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS apps (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    block_id     INTEGER NOT NULL,
    process_name TEXT NOT NULL,
    FOREIGN KEY (block_id) REFERENCES blocks(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS active_blocks (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    block_id     INTEGER UNIQUE NOT NULL,
    locked       BOOLEAN NOT NULL DEFAULT 0,
    lock_chars   INTEGER NOT NULL DEFAULT 0,
    activated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (block_id) REFERENCES blocks(id) ON DELETE CASCADE
);
`

// Opening and closing the database

// OpenDB opens or creates a SQLite database at the given path.
//
//  1. Open a connection using the sqlite driver registered by modernc.org/sqlite.
//  2. Enable foreign keys explicitly. SQLite may leave them disabled by default, which prevents ON DELETE CASCADE from working.
//  3. Enable write-ahead logging (WAL) so the daemon can read while the CLI writes. This reduces contention compared with the rollback journal.
//  4. Run the migrations to ensure that all tables exist.
func OpenDB(dbPath string) (*DB, error) {
	// The driver registers as "sqlite". dbPath points to the .db file on disk.
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("could not open database at '%s': %w", dbPath, err)
	}

	// Open may only validate the parameters. Ping forces an actual connection so
	// we can check that the database is reachable.
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not connect to the database: %w", err)
	}

	// Explicitly enable foreign key enforcement. Otherwise SQLite can ignore
	// foreign keys and skip cascading deletes.
	if _, err := conn.Exec("PRAGMA foreign_keys = ON"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not enable foreign keys: %w", err)
	}

	// WAL allows reads during a write. With the default rollback journal, writes
	// can block readers.
	if _, err := conn.Exec("PRAGMA journal_mode = WAL"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not enable WAL mode: %w", err)
	}

	// IF NOT EXISTS makes it safe to run the migrations every time we open the
	// database.
	if _, err := conn.Exec(migrations); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not create database tables: %w", err)
	}

	return &DB{conn: conn}, nil
}

// Close releases the database connection. Use defer db.Close() when finished
// with the database.
func (d *DB) Close() error {
	if err := d.conn.Close(); err != nil {
		return fmt.Errorf("could not close the database: %w", err)
	}
	return nil
}

// Creating, reading, updating and deleting blocks

// CreateBlock creates a block with the given name. The database rejects
// duplicate names.
func (d *DB) CreateBlock(name string) error {
	_, err := d.conn.Exec("INSERT INTO blocks (name) VALUES (?)", name)
	if err != nil {
		// Explain the uniqueness constraint in terms of the block name.
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("a block named '%s' already exists", name)
		}
		return fmt.Errorf("could not create block '%s': %w", name, err)
	}
	return nil
}

// editableBlockID checks the lock in the same SQLite transaction as the edit.
// A concurrent activation cannot slip between the check and a successful write.
func editableBlockID(tx *sql.Tx, name string) (int, error) {
	var id int
	var locked bool
	err := tx.QueryRow(`
		SELECT b.id, COALESCE(ab.locked, 0)
		FROM blocks b LEFT JOIN active_blocks ab ON ab.block_id = b.id
		WHERE b.name = ?
	`, name).Scan(&id, &locked)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("block '%s' was not found", name)
	}
	if err != nil {
		return 0, fmt.Errorf("could not check lock for block '%s': %w", name, err)
	}
	if locked {
		return 0, fmt.Errorf("block '%s' is locked. Run 'open-turkey unlock <block>' before editing it", name)
	}
	return id, nil
}

// AddSites adds domains to an existing block in a single transaction. If the
// third insert fails, for example, the first two roll back as well. This keeps
// the list consistent.
func (d *DB) AddSites(blockName string, domains []string) error {
	// Start the transaction.
	tx, err := d.conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	// A deferred rollback is safe after a successful commit because it has no
	// further effect.
	defer tx.Rollback()

	blockID, err := editableBlockID(tx, blockName)
	if err != nil {
		return err
	}

	// Prepare the statement once and reuse it for each domain to avoid preparing
	// a separate INSERT for every row.
	stmt, err := tx.Prepare("INSERT INTO sites (block_id, domain) VALUES (?, ?)")
	if err != nil {
		return fmt.Errorf("could not prepare site insertion: %w", err)
	}
	defer stmt.Close()

	for _, domain := range domains {
		if _, err := stmt.Exec(blockID, domain); err != nil {
			return fmt.Errorf("could not add domain '%s' to block '%s': %w", domain, blockName, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not save sites for block '%s': %w", blockName, err)
	}

	return nil
}

// AddApps adds process names to an existing block. Like AddSites, it uses a
// transaction to keep the batch atomic.
func (d *DB) AddApps(blockName string, processNames []string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	blockID, err := editableBlockID(tx, blockName)
	if err != nil {
		return err
	}

	stmt, err := tx.Prepare("INSERT INTO apps (block_id, process_name) VALUES (?, ?)")
	if err != nil {
		return fmt.Errorf("could not prepare app insertion: %w", err)
	}
	defer stmt.Close()

	for _, name := range processNames {
		if _, err := stmt.Exec(blockID, name); err != nil {
			return fmt.Errorf("could not add process '%s' to block '%s': %w", name, blockName, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not save apps for block '%s': %w", blockName, err)
	}

	return nil
}

// RemoveSites removes domains from an existing block. If a requested domain is
// missing, the operation returns an error and rolls back the batch.
func (d *DB) RemoveSites(blockName string, domains []string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	blockID, err := editableBlockID(tx, blockName)
	if err != nil {
		return err
	}

	stmt, err := tx.Prepare("DELETE FROM sites WHERE block_id = ? AND domain = ?")
	if err != nil {
		return fmt.Errorf("could not prepare site removal: %w", err)
	}
	defer stmt.Close()

	for _, domain := range domains {
		result, err := stmt.Exec(blockID, domain)
		if err != nil {
			return fmt.Errorf("could not remove domain '%s' from block '%s': %w", domain, blockName, err)
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("could not verify removal of domain '%s': %w", domain, err)
		}
		if rowsAffected == 0 {
			return fmt.Errorf("domain '%s' was not found in block '%s'", domain, blockName)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not save site removals for block '%s': %w", blockName, err)
	}

	return nil
}

// RemoveApps removes process names from an existing block. If a requested
// process is missing, the operation returns an error and rolls back the batch.
func (d *DB) RemoveApps(blockName string, processNames []string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	blockID, err := editableBlockID(tx, blockName)
	if err != nil {
		return err
	}

	stmt, err := tx.Prepare("DELETE FROM apps WHERE block_id = ? AND process_name = ?")
	if err != nil {
		return fmt.Errorf("could not prepare app removal: %w", err)
	}
	defer stmt.Close()

	for _, name := range processNames {
		result, err := stmt.Exec(blockID, name)
		if err != nil {
			return fmt.Errorf("could not remove process '%s' from block '%s': %w", name, blockName, err)
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("could not verify removal of process '%s': %w", name, err)
		}
		if rowsAffected == 0 {
			return fmt.Errorf("process '%s' was not found in block '%s'", name, blockName)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not save app removals for block '%s': %w", blockName, err)
	}

	return nil
}

// ListBlocks retrieves all blocks and their site and app counts in one query.
// LEFT JOIN includes blocks with no sites or apps, with a count of zero.
// COUNT(DISTINCT ...) avoids double counting across multiple joins.
func (d *DB) ListBlocks() ([]Block, error) {
	query := `
		SELECT
			b.id,
			b.name,
			COUNT(DISTINCT s.id) AS site_count,
			COUNT(DISTINCT a.id) AS app_count,
			b.created_at
		FROM blocks b
		LEFT JOIN sites s ON s.block_id = b.id
		LEFT JOIN apps  a ON a.block_id = b.id
		GROUP BY b.id
		ORDER BY b.name
	`

	rows, err := d.conn.Query(query)
	if err != nil {
		return nil, fmt.Errorf("could not list blocks: %w", err)
	}
	// Release the cursor on return. Otherwise it can hold a connection open and
	// cause a deadlock.
	defer rows.Close()

	var blocks []Block
	for rows.Next() {
		var b Block
		if err := rows.Scan(&b.ID, &b.Name, &b.SiteCount, &b.AppCount, &b.CreatedAt); err != nil {
			return nil, fmt.Errorf("could not read block data: %w", err)
		}
		blocks = append(blocks, b)
	}

	// Check rows.Err for failures during iteration, including errors that occur
	// after the initial query succeeds.
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over blocks: %w", err)
	}

	return blocks, nil
}

// GetBlock returns the block's sites, apps and activation state.
func (d *DB) GetBlock(name string) (*BlockDetail, error) {
	// Use a LEFT JOIN to include the basic details even if there is no matching
	// row in active_blocks.
	var detail BlockDetail
	err := d.conn.QueryRow(`
		SELECT
			b.id,
			b.name,
			b.created_at,
			CASE WHEN ab.id IS NOT NULL THEN 1 ELSE 0 END AS active,
			COALESCE(ab.locked, 0) AS locked,
			COALESCE(ab.lock_chars, 0) AS lock_chars
		FROM blocks b
		LEFT JOIN active_blocks ab ON ab.block_id = b.id
		WHERE b.name = ?
	`, name).Scan(
		&detail.ID,
		&detail.Name,
		&detail.CreatedAt,
		&detail.Active,
		&detail.Locked,
		&detail.LockChars,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("block '%s' was not found", name)
	}
	if err != nil {
		return nil, fmt.Errorf("could not retrieve block '%s': %w", name, err)
	}

	// Load the block's sites.
	detail.Sites, err = d.getBlockSites(detail.ID)
	if err != nil {
		return nil, err
	}

	// Load the block's apps.
	detail.Apps, err = d.getBlockApps(detail.ID)
	if err != nil {
		return nil, err
	}

	return &detail, nil
}

// RemoveBlock deletes a block by name. Users must deactivate a block first to
// avoid accidentally removing a block while it is in use.
func (d *DB) RemoveBlock(name string) error {
	// Check activity in the DELETE itself so a concurrent start cannot
	// activate the block between the check and the deletion.
	result, err := d.conn.Exec(`
		DELETE FROM blocks WHERE name = ?
		AND NOT EXISTS (SELECT 1 FROM active_blocks WHERE block_id = blocks.id)
	`, name)
	if err != nil {
		return fmt.Errorf("could not remove block '%s': %w", name, err)
	}

	// Distinguish an active block from a missing one if nothing was deleted.
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify removal of block '%s': %w", name, err)
	}
	if rowsAffected == 0 {
		active, err := d.IsBlockActive(name)
		if err != nil {
			return err
		}
		if active {
			return fmt.Errorf("cannot remove active block '%s'. Deactivate it first", name)
		}
		return fmt.Errorf("block '%s' was not found", name)
	}

	return nil
}

// Activating and deactivating blocks

// ActivateBlock marks a block as active so the daemon enforces its site and app
// rules. When locked is true, stopping the block requires an unlock challenge.
// The lockChars parameter determines how many random characters to type. A
// longer challenge makes deactivation more deliberate. For a locked block it
// must be within the limits of the lock package, so an invalid length never
// reaches the database.
func (d *DB) ActivateBlock(name string, locked bool, lockChars int) error {
	if locked {
		if err := lock.ValidateLength(lockChars); err != nil {
			return fmt.Errorf("could not lock block '%s': %w", name, err)
		}
	}

	blockID, err := d.getBlockID(name)
	if err != nil {
		return err
	}

	_, err = d.conn.Exec(
		"INSERT INTO active_blocks (block_id, locked, lock_chars) VALUES (?, ?, ?)",
		blockID, locked, lockChars,
	)
	if err != nil {
		// The unique block_id constraint rejects a second activation.
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("block '%s' is already active", name)
		}
		return fmt.Errorf("could not activate block '%s': %w", name, err)
	}

	return nil
}

// DeactivateBlock removes a block from active_blocks and returns an error if it
// was already inactive.
func (d *DB) DeactivateBlock(name string) error {
	blockID, err := d.getBlockID(name)
	if err != nil {
		return err
	}

	result, err := d.conn.Exec("DELETE FROM active_blocks WHERE block_id = ?", blockID)
	if err != nil {
		return fmt.Errorf("could not deactivate block '%s': %w", name, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify deactivation of block '%s': %w", name, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("block '%s' is inactive", name)
	}

	return nil
}

// IsBlockActive reports whether a block is currently active.
func (d *DB) IsBlockActive(name string) (bool, error) {
	var count int
	err := d.conn.QueryRow(`
		SELECT COUNT(*) FROM active_blocks ab
		JOIN blocks b ON b.id = ab.block_id
		WHERE b.name = ?
	`, name).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("could not check whether block '%s' is active: %w", name, err)
	}
	return count > 0, nil
}

// IsBlockLocked reports whether an active block is locked. It returns false for
// an inactive block.
func (d *DB) IsBlockLocked(name string) (bool, error) {
	var locked bool
	err := d.conn.QueryRow(`
		SELECT COALESCE(ab.locked, 0) FROM active_blocks ab
		JOIN blocks b ON b.id = ab.block_id
		WHERE b.name = ?
	`, name).Scan(&locked)
	if err == sql.ErrNoRows {
		// An inactive block has no lock.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("could not check whether block '%s' is locked: %w", name, err)
	}
	return locked, nil
}

// Active block queries for the daemon

// GetActiveBlocks returns all active blocks with their sites and apps so the
// daemon knows what to enforce.
func (d *DB) GetActiveBlocks() ([]ActiveBlockDetail, error) {
	rows, err := d.conn.Query(`
		SELECT b.id, b.name, ab.locked, ab.lock_chars
		FROM active_blocks ab
		JOIN blocks b ON b.id = ab.block_id
	`)
	if err != nil {
		return nil, fmt.Errorf("could not retrieve active blocks: %w", err)
	}
	defer rows.Close()

	var activeBlocks []ActiveBlockDetail
	for rows.Next() {
		var blockID int
		var abd ActiveBlockDetail

		if err := rows.Scan(&blockID, &abd.BlockName, &abd.Locked, &abd.LockChars); err != nil {
			return nil, fmt.Errorf("could not read active block: %w", err)
		}

		// Load the sites and apps for each active block.
		abd.Sites, err = d.getBlockSites(blockID)
		if err != nil {
			return nil, err
		}

		abd.Apps, err = d.getBlockApps(blockID)
		if err != nil {
			return nil, err
		}

		activeBlocks = append(activeBlocks, abd)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over active blocks: %w", err)
	}

	return activeBlocks, nil
}

// GetAllBlockedDomains returns a flat list of domains from all active blocks.
// Updating /etc/hosts and firewall rules requires the combined list, regardless
// of which block contains each domain.
func (d *DB) GetAllBlockedDomains() ([]string, error) {
	rows, err := d.conn.Query(`
		SELECT DISTINCT s.domain
		FROM sites s
		JOIN active_blocks ab ON ab.block_id = s.block_id
		ORDER BY s.domain
	`)
	if err != nil {
		return nil, fmt.Errorf("could not retrieve blocked domains: %w", err)
	}
	defer rows.Close()

	var domains []string
	for rows.Next() {
		var domain string
		if err := rows.Scan(&domain); err != nil {
			return nil, fmt.Errorf("could not read blocked domain: %w", err)
		}
		domains = append(domains, domain)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over blocked domains: %w", err)
	}

	return domains, nil
}

// GetAllBlockedApps returns the process names from all active blocks so
// enforcement can terminate matching applications.
func (d *DB) GetAllBlockedApps() ([]string, error) {
	rows, err := d.conn.Query(`
		SELECT DISTINCT a.process_name
		FROM apps a
		JOIN active_blocks ab ON ab.block_id = a.block_id
		ORDER BY a.process_name
	`)
	if err != nil {
		return nil, fmt.Errorf("could not retrieve blocked apps: %w", err)
	}
	defer rows.Close()

	var apps []string
	for rows.Next() {
		var app string
		if err := rows.Scan(&app); err != nil {
			return nil, fmt.Errorf("could not read blocked app: %w", err)
		}
		apps = append(apps, app)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over blocked apps: %w", err)
	}

	return apps, nil
}

// Data maintenance

// SiteRow holds the ID and domain of a row in sites.
type SiteRow struct {
	ID     int
	Domain string
}

// GetAllSitesRaw returns site IDs and domains across all blocks for data
// migration and normalization.
func (d *DB) GetAllSitesRaw() ([]SiteRow, error) {
	rows, err := d.conn.Query("SELECT id, domain FROM sites")
	if err != nil {
		return nil, fmt.Errorf("could not retrieve sites: %w", err)
	}
	defer rows.Close()

	var sites []SiteRow
	for rows.Next() {
		var s SiteRow
		if err := rows.Scan(&s.ID, &s.Domain); err != nil {
			return nil, fmt.Errorf("could not read site: %w", err)
		}
		sites = append(sites, s)
	}
	return sites, rows.Err()
}

// UpdateSiteDomain updates a site's domain by ID.
func (d *DB) UpdateSiteDomain(id int, domain string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	var name string
	if err := tx.QueryRow(`
		SELECT b.name FROM blocks b JOIN sites s ON s.block_id = b.id WHERE s.id = ?
	`, id).Scan(&name); err != nil {
		return fmt.Errorf("could not find the block for site %d: %w", id, err)
	}
	if _, err := editableBlockID(tx, name); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE sites SET domain = ? WHERE id = ?", domain, id); err != nil {
		return fmt.Errorf("could not update site %d: %w", id, err)
	}
	return tx.Commit()
}

// Private helpers

// getBlockID translates a user-supplied name into the internal ID used by
// database operations.
func (d *DB) getBlockID(name string) (int, error) {
	var id int
	err := d.conn.QueryRow("SELECT id FROM blocks WHERE name = ?", name).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("block '%s' was not found", name)
	}
	if err != nil {
		return 0, fmt.Errorf("could not retrieve block '%s': %w", name, err)
	}
	return id, nil
}

// getBlockSites returns all domains for the given block ID.
func (d *DB) getBlockSites(blockID int) ([]string, error) {
	rows, err := d.conn.Query("SELECT domain FROM sites WHERE block_id = ? ORDER BY domain", blockID)
	if err != nil {
		return nil, fmt.Errorf("could not retrieve sites for the block: %w", err)
	}
	defer rows.Close()

	var sites []string
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return nil, fmt.Errorf("could not read site: %w", err)
		}
		sites = append(sites, site)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over sites: %w", err)
	}

	return sites, nil
}

// getBlockApps returns all process names for the given block ID.
func (d *DB) getBlockApps(blockID int) ([]string, error) {
	rows, err := d.conn.Query("SELECT process_name FROM apps WHERE block_id = ? ORDER BY process_name", blockID)
	if err != nil {
		return nil, fmt.Errorf("could not retrieve apps for the block: %w", err)
	}
	defer rows.Close()

	var apps []string
	for rows.Next() {
		var app string
		if err := rows.Scan(&app); err != nil {
			return nil, fmt.Errorf("could not read app: %w", err)
		}
		apps = append(apps, app)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over apps: %w", err)
	}

	return apps, nil
}
