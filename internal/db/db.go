// Package db provides SQLite access for Open Turkey.
//
// The modernc.org/sqlite driver is written entirely in Go. It needs neither CGo
// nor system C libraries, which simplifies cross-compilation and distribution of
// the binary.
package db

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"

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
//
// ActivationID is the id of the block's row in active_blocks, or zero for an
// inactive block. A command that checks an activation and later ends it passes
// this ID to DeactivateActivation, so it cannot end a newer activation.
type BlockDetail struct {
	ID           int
	Name         string
	Sites        []string
	Apps         []string
	Active       bool
	ActivationID int
	Locked       bool
	LockChars    int
	CreatedAt    string
}

// BlockStatus holds the activation and lock state shown by "open-turkey status".
type BlockStatus struct {
	Name      string
	Active    bool
	Locked    bool
	LockChars int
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
// prevents duplicate activations. Rows are inserted and deleted but never
// updated, and AUTOINCREMENT never reuses an id, so an id names exactly one
// activation and its lock.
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

// uniqueRules keeps each site and app once per block. Databases created before
// the unique indexes may repeat a value within a block, which the indexes
// would reject, and may hold process names with capitals. The process layer
// compares names in lowercase, so it treats "Steam" and "steam" as one app.
//
// The first two statements delete blank sites and apps, which older versions
// saved and remove-site and remove-app now reject. The process layer and the
// other layers skip a blank value or match it against nothing a user meant.
// The next two keep the oldest row of each repeated value, comparing process
// names in lowercase and without surrounding whitespace, and the UPDATE saves
// the remaining names in that form, the one add-app saves. A block, locked or
// not, therefore still blocks the same sites and apps, except that a process
// name saved with surrounding spaces now matches that process. The activation
// and lock of a block are never changed, even if it is left empty.
// The unique indexes start with block_id, so they also serve the lookups by
// block that the older single-column indexes served, and those are dropped.
// Every statement is idempotent, and openDB runs them only while a unique
// index is missing.
const uniqueRules = `
DELETE FROM sites WHERE trim(domain, ' ' || char(9, 10, 13)) = '';
DELETE FROM apps  WHERE trim(process_name, ' ' || char(9, 10, 13)) = '';
DELETE FROM sites WHERE id NOT IN (SELECT MIN(id) FROM sites GROUP BY block_id, domain);
DELETE FROM apps  WHERE id NOT IN (
    SELECT MIN(id) FROM apps GROUP BY block_id, lower(trim(process_name, ' ' || char(9, 10, 13))));
UPDATE apps SET process_name = lower(trim(process_name, ' ' || char(9, 10, 13)))
    WHERE process_name != lower(trim(process_name, ' ' || char(9, 10, 13)));
CREATE UNIQUE INDEX IF NOT EXISTS idx_sites_block_domain  ON sites(block_id, domain);
CREATE UNIQUE INDEX IF NOT EXISTS idx_apps_block_process ON apps(block_id, process_name);
DROP INDEX IF EXISTS idx_sites_block_id;
DROP INDEX IF EXISTS idx_apps_block_id;
`

// Opening and closing the database

// defaultBusyTimeout bounds how long a statement waits for another process to release
// the write lock before it fails with "database is locked". Open Turkey's
// transactions last milliseconds, so the wait is normally short. The bound
// keeps a stuck writer from hanging a command or the daemon forever.
const defaultBusyTimeout = 5 * time.Second

// OpenDB opens or creates a SQLite database at the given path and creates any
// missing tables. It waits up to defaultBusyTimeout for other writers.
func OpenDB(dbPath string) (*DB, error) {
	return openDB(dbPath, defaultBusyTimeout)
}

// openDB configures every connection through the connection string, because
// database/sql keeps a pool of connections and a PRAGMA run with Exec reaches
// only one of them. The driver runs busy_timeout first on each new connection.
//
//   - busy_timeout makes a statement wait for another writer instead of
//     failing at once.
//   - foreign_keys enables ON DELETE CASCADE, which SQLite leaves disabled on
//     each new connection.
//   - journal_mode=WAL lets the daemon read while the CLI writes. It is stored
//     in the file, so repeating it on later connections changes nothing.
//   - _txlock=immediate starts every transaction with BEGIN IMMEDIATE. The
//     edits read the lock state before they write. A deferred transaction would
//     take the write lock only at its first write, and if another process
//     wrote in between, SQLite would fail it at once with SQLITE_BUSY without
//     waiting. Taking the lock at BEGIN lets busy_timeout apply.
func openDB(dbPath string, busyTimeout time.Duration) (*DB, error) {
	params := url.Values{}
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", "journal_mode(WAL)")
	params.Set("_txlock", "immediate")

	// The driver registers as "sqlite" and reads the parameters after "?".
	conn, err := sql.Open("sqlite", dbPath+"?"+params.Encode())
	if err != nil {
		return nil, fmt.Errorf("could not open database at '%s': %w", dbPath, err)
	}

	// Open may only validate the parameters. Ping forces an actual connection,
	// which also applies the settings above, so an error appears here.
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not connect to the database: %w", err)
	}

	// IF NOT EXISTS makes it safe to run the migrations every time we open the
	// database.
	if _, err := conn.Exec(migrations); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not create database tables: %w", err)
	}

	if err := addUniqueRules(conn); err != nil {
		conn.Close()
		return nil, err
	}

	return &DB{conn: conn}, nil
}

// addUniqueRules runs uniqueRules in one transaction when an index is missing,
// so opening a migrated database never waits for the write lock.
func addUniqueRules(conn *sql.DB) error {
	var indexes int
	if err := conn.QueryRow(`
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name IN ('idx_sites_block_domain', 'idx_apps_block_process')
	`).Scan(&indexes); err != nil {
		return fmt.Errorf("could not check the unique indexes: %w", err)
	}
	if indexes == 2 {
		return nil
	}

	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(uniqueRules); err != nil {
		return fmt.Errorf("could not merge repeated sites and apps: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not save the merged sites and apps: %w", err)
	}
	return nil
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
// It also reports whether the block is active, so the caller knows whether the
// edit changes what is enforced.
func editableBlockID(tx *sql.Tx, name string) (id int, active bool, err error) {
	var locked bool
	err = tx.QueryRow(`
		SELECT b.id, ab.id IS NOT NULL, COALESCE(ab.locked, 0)
		FROM blocks b LEFT JOIN active_blocks ab ON ab.block_id = b.id
		WHERE b.name = ?
	`, name).Scan(&id, &active, &locked)
	if err == sql.ErrNoRows {
		return 0, false, fmt.Errorf("block '%s' was not found", name)
	}
	if err != nil {
		return 0, false, fmt.Errorf("could not check lock for block '%s': %w", name, err)
	}
	if locked {
		return 0, false, fmt.Errorf("block '%s' is locked. Run 'open-turkey unlock <block>' before editing it", name)
	}
	return id, active, nil
}

// AddSites adds domains to an existing block in a single transaction. If the
// third insert fails, for example, the first two roll back as well. This keeps
// the list consistent. A domain the block already has is skipped and returned
// in existing, because the unique index keeps one row per domain and block.
//
// AddSites, AddApps, RemoveSites and RemoveApps report whether the block was
// active when the edit was saved, so the caller knows to refresh enforcement.
func (d *DB) AddSites(blockName string, domains []string) (existing []string, active bool, err error) {
	return d.addRules(blockName, domains, "domain",
		"INSERT INTO sites (block_id, domain) VALUES (?, ?) ON CONFLICT (block_id, domain) DO NOTHING")
}

// AddApps adds process names to an existing block, like AddSites.
func (d *DB) AddApps(blockName string, processNames []string) (existing []string, active bool, err error) {
	return d.addRules(blockName, processNames, "process",
		"INSERT INTO apps (block_id, process_name) VALUES (?, ?) ON CONFLICT (block_id, process_name) DO NOTHING")
}

// addRules runs insert, which skips a value the block already has, for each
// value in one transaction and returns the skipped values.
func (d *DB) addRules(blockName string, values []string, kind, insert string) (existing []string, active bool, err error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return nil, false, fmt.Errorf("could not start transaction: %w", err)
	}
	// A deferred rollback is safe after a successful commit because it has no
	// further effect.
	defer tx.Rollback()

	blockID, active, err := editableBlockID(tx, blockName)
	if err != nil {
		return nil, false, err
	}

	// Prepare the statement once and reuse it for each value to avoid preparing
	// a separate INSERT for every row.
	stmt, err := tx.Prepare(insert)
	if err != nil {
		return nil, false, fmt.Errorf("could not prepare %s insertion: %w", kind, err)
	}
	defer stmt.Close()

	for _, value := range values {
		inserted, err := rowsChanged(stmt.Exec(blockID, value))
		if err != nil {
			return nil, false, fmt.Errorf("could not add %s '%s' to block '%s': %w", kind, value, blockName, err)
		}
		if inserted == 0 {
			existing = append(existing, value)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("could not save the edit of block '%s': %w", blockName, err)
	}

	return existing, active, nil
}

// rowsChanged returns how many rows the statement whose result it receives
// changed.
func rowsChanged(result sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// RemoveSites removes domains from an existing block. If a requested domain is
// missing, the operation returns an error and rolls back the batch. An active
// block left with no sites or apps is deactivated in the same transaction.
func (d *DB) RemoveSites(blockName string, domains []string) (active bool, err error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return false, fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	blockID, active, err := editableBlockID(tx, blockName)
	if err != nil {
		return false, err
	}

	stmt, err := tx.Prepare("DELETE FROM sites WHERE block_id = ? AND domain = ?")
	if err != nil {
		return false, fmt.Errorf("could not prepare site removal: %w", err)
	}
	defer stmt.Close()

	for _, domain := range domains {
		result, err := stmt.Exec(blockID, domain)
		if err != nil {
			return false, fmt.Errorf("could not remove domain '%s' from block '%s': %w", domain, blockName, err)
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("could not verify removal of domain '%s': %w", domain, err)
		}
		if rowsAffected == 0 {
			return false, fmt.Errorf("domain '%s' was not found in block '%s'", domain, blockName)
		}
	}

	if active {
		if _, err := deactivateIfEmpty(tx, blockID); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("could not save site removals for block '%s': %w", blockName, err)
	}

	return active, nil
}

// RemoveApps removes process names from an existing block. If a requested
// process is missing, the operation returns an error and rolls back the batch.
// Like RemoveSites, it deactivates an active block left with no sites or apps.
func (d *DB) RemoveApps(blockName string, processNames []string) (active bool, err error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return false, fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	blockID, active, err := editableBlockID(tx, blockName)
	if err != nil {
		return false, err
	}

	stmt, err := tx.Prepare("DELETE FROM apps WHERE block_id = ? AND process_name = ?")
	if err != nil {
		return false, fmt.Errorf("could not prepare app removal: %w", err)
	}
	defer stmt.Close()

	for _, name := range processNames {
		result, err := stmt.Exec(blockID, name)
		if err != nil {
			return false, fmt.Errorf("could not remove process '%s' from block '%s': %w", name, blockName, err)
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("could not verify removal of process '%s': %w", name, err)
		}
		if rowsAffected == 0 {
			return false, fmt.Errorf("process '%s' was not found in block '%s'", name, blockName)
		}
	}

	if active {
		if _, err := deactivateIfEmpty(tx, blockID); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("could not save app removals for block '%s': %w", blockName, err)
	}

	return active, nil
}

// deactivateIfEmpty deactivates a block left with no sites or apps and reports
// whether it did. The edit that removed the last rule calls it in its own
// transaction, after checking that the block is unlocked, so the row it
// deletes is the activation that was checked, never a later one.
func deactivateIfEmpty(tx *sql.Tx, blockID int) (bool, error) {
	deactivated, err := rowsChanged(tx.Exec(`
		DELETE FROM active_blocks WHERE block_id = ?1
		AND NOT EXISTS (SELECT 1 FROM sites WHERE block_id = ?1)
		AND NOT EXISTS (SELECT 1 FROM apps WHERE block_id = ?1)
	`, blockID))
	if err != nil {
		return false, fmt.Errorf("could not deactivate the empty block: %w", err)
	}
	return deactivated > 0, nil
}

// ListBlocks retrieves all blocks and their site and app counts in one query.
// Scalar subqueries against the indexed block_id columns avoid the sites x apps
// Cartesian product that two direct LEFT JOINs would produce on large blocks.
func (d *DB) ListBlocks() ([]Block, error) {
	query := `
		SELECT
			b.id,
			b.name,
			(SELECT COUNT(*) FROM sites s WHERE s.block_id = b.id) AS site_count,
			(SELECT COUNT(*) FROM apps  a WHERE a.block_id = b.id) AS app_count,
			b.created_at
		FROM blocks b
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

// ListBlockStatuses returns every block's activation and lock summary in a
// single query, avoiding N+1 GetBlock lookups and loading unused site/app lists.
func (d *DB) ListBlockStatuses() ([]BlockStatus, error) {
	rows, err := d.conn.Query(`
		SELECT
			b.name,
			CASE WHEN ab.id IS NOT NULL THEN 1 ELSE 0 END AS active,
			COALESCE(ab.locked, 0) AS locked,
			COALESCE(ab.lock_chars, 0) AS lock_chars
		FROM blocks b
		LEFT JOIN active_blocks ab ON ab.block_id = b.id
		ORDER BY b.name
	`)
	if err != nil {
		return nil, fmt.Errorf("could not list block statuses: %w", err)
	}
	defer rows.Close()

	var statuses []BlockStatus
	for rows.Next() {
		var s BlockStatus
		if err := rows.Scan(&s.Name, &s.Active, &s.Locked, &s.LockChars); err != nil {
			return nil, fmt.Errorf("could not read block status: %w", err)
		}
		statuses = append(statuses, s)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not iterate over block statuses: %w", err)
	}

	return statuses, nil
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
			COALESCE(ab.id, 0) AS activation_id,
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
		&detail.ActivationID,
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
//
// Activating an empty block would have no effect. The INSERT itself checks
// that the block has sites or apps, so a concurrent removal of the last rule
// cannot leave an empty block active.
func (d *DB) ActivateBlock(name string, locked bool, lockChars int) error {
	if locked {
		if err := lock.ValidateLength(lockChars); err != nil {
			return fmt.Errorf("could not lock block '%s': %w", name, err)
		}
	}

	result, err := d.conn.Exec(`
		INSERT INTO active_blocks (block_id, locked, lock_chars)
		SELECT id, ?, ? FROM blocks WHERE name = ?
		AND (EXISTS (SELECT 1 FROM sites WHERE block_id = blocks.id)
			OR EXISTS (SELECT 1 FROM apps WHERE block_id = blocks.id))
	`, locked, lockChars, name)
	if err != nil {
		// The unique block_id constraint rejects a second activation.
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("block '%s' is already active", name)
		}
		return fmt.Errorf("could not activate block '%s': %w", name, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify activation of block '%s': %w", name, err)
	}
	if rowsAffected == 0 {
		// Nothing was inserted. Distinguish a missing block from an empty one.
		if _, err := d.getBlockID(name); err != nil {
			return err
		}
		return fmt.Errorf("block '%s' has no sites or apps. Use 'open-turkey block add-site' or 'open-turkey block add-app' first", name)
	}

	return nil
}

// StopBlock deactivates an unlocked block. The lock check is part of the
// DELETE, so a block that a concurrent start locked stays active and locked.
func (d *DB) StopBlock(name string) error {
	result, err := d.conn.Exec(`
		DELETE FROM active_blocks WHERE locked = 0
		AND block_id = (SELECT id FROM blocks WHERE name = ?)
	`, name)
	if err != nil {
		return fmt.Errorf("could not deactivate block '%s': %w", name, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify deactivation of block '%s': %w", name, err)
	}
	if rowsAffected == 0 {
		// Nothing was deactivated. Explain why.
		detail, err := d.GetBlock(name)
		if err != nil {
			return err
		}
		switch {
		case detail.Locked:
			return fmt.Errorf("block '%s' is locked. Use 'open-turkey unlock' first", name)
		case detail.Active:
			// Another command started the block after the DELETE.
			return fmt.Errorf("block '%s' was started again while stopping it. Run 'open-turkey stop' again", name)
		}
		return fmt.Errorf("block '%s' is inactive", name)
	}

	return nil
}

// DeactivateActivation ends the activation that the caller checked, given the
// ActivationID that GetBlock returned. The unlock command uses it after the
// typing challenge. If the block was stopped or started again in the meantime,
// that row no longer exists, nothing is deactivated and the newer activation,
// with its own lock, stays in effect.
func (d *DB) DeactivateActivation(name string, activationID int) error {
	// The block check keeps an ID from another block from ending this one.
	result, err := d.conn.Exec(`
		DELETE FROM active_blocks WHERE id = ?
		AND block_id = (SELECT id FROM blocks WHERE name = ?)
	`, activationID, name)
	if err != nil {
		return fmt.Errorf("could not deactivate block '%s': %w", name, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify deactivation of block '%s': %w", name, err)
	}
	if rowsAffected == 0 {
		active, err := d.IsBlockActive(name)
		if err != nil {
			return err
		}
		if !active {
			return fmt.Errorf("block '%s' was already deactivated by another command", name)
		}
		return fmt.Errorf("block '%s' was stopped and started again by another command. The new activation stays in effect", name)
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

// Active block queries for the daemon

// GetActiveEnforcement returns whether any block is active along with the
// deduplicated lists of blocked domains and apps across all active blocks.
// When no blocks are active, it returns after a single existence query without
// scanning sites or apps.
func (d *DB) GetActiveEnforcement() (hasActive bool, domains []string, apps []string, err error) {
	if err := d.conn.QueryRow("SELECT EXISTS(SELECT 1 FROM active_blocks)").Scan(&hasActive); err != nil {
		return false, nil, nil, fmt.Errorf("could not check active blocks: %w", err)
	}
	if !hasActive {
		return false, nil, nil, nil
	}

	domains, err = d.GetAllBlockedDomains()
	if err != nil {
		return true, nil, nil, err
	}

	apps, err = d.GetAllBlockedApps()
	if err != nil {
		return true, nil, nil, err
	}

	return true, domains, apps, nil
}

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

// SiteNormalization reports what NormalizeSiteDomains changed.
type SiteNormalization struct {
	// Updated counts the sites saved again with their normalized domain.
	Updated int
	// Merged counts the sites deleted because their block already had the
	// normalized domain. The block still blocks that domain.
	Merged int
	// Invalid lists the sites deleted because their domain names no host, so
	// no enforcement layer blocked them.
	Invalid []Site
	// Stopped lists the active blocks deactivated because deleting their
	// invalid sites left them with no sites or apps.
	Stopped []string
	// Skipped lists the locked blocks whose sites were left as saved.
	Skipped []string
}

// Site names a site row by its block and stored domain.
type Site struct {
	Block, Domain string
}

// NormalizeSiteDomains saves every stored domain as normalize(domain) in one
// transaction, so it checks each lock in the same transaction as the writes.
// The unique index keeps one row per domain and block, so a site whose
// normalized domain is already in its block is deleted instead. A site whose
// domain normalizes to "" is deleted as well, and an active block that this
// leaves empty is deactivated, as RemoveSites does. A locked block cannot be
// edited, so its sites keep their domains and its name is reported once in
// Skipped, in name order. The lock test matches editableBlockID.
func (d *DB) NormalizeSiteDomains(normalize func(string) string) (SiteNormalization, error) {
	var report SiteNormalization
	tx, err := d.conn.Begin()
	if err != nil {
		return report, fmt.Errorf("could not start transaction: %w", err)
	}
	defer tx.Rollback()

	type site struct {
		Site
		id, blockID int
		locked      bool
	}
	rows, err := tx.Query(`
		SELECT s.id, b.id, s.domain, b.name, COALESCE(ab.locked, 0)
		FROM sites s
		JOIN blocks b ON b.id = s.block_id
		LEFT JOIN active_blocks ab ON ab.block_id = b.id
		ORDER BY b.name, s.id
	`)
	if err != nil {
		return report, fmt.Errorf("could not retrieve sites: %w", err)
	}
	// Read every row before writing, so no statement runs while the query that
	// selects the same table is still open.
	var sites []site
	for rows.Next() {
		var s site
		if err := rows.Scan(&s.id, &s.blockID, &s.Domain, &s.Block, &s.locked); err != nil {
			rows.Close()
			return report, fmt.Errorf("could not read site: %w", err)
		}
		sites = append(sites, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return report, fmt.Errorf("could not iterate over sites: %w", err)
	}

	for _, s := range sites {
		normalized := normalize(s.Domain)
		if normalized == s.Domain && normalized != "" {
			continue
		}
		if s.locked {
			if n := len(report.Skipped); n == 0 || report.Skipped[n-1] != s.Block {
				report.Skipped = append(report.Skipped, s.Block)
			}
			continue
		}

		if normalized == "" {
			if _, err := tx.Exec("DELETE FROM sites WHERE id = ?", s.id); err != nil {
				return report, fmt.Errorf("could not remove site '%s' from block '%s': %w", s.Domain, s.Block, err)
			}
			report.Invalid = append(report.Invalid, s.Site)
			stopped, err := deactivateIfEmpty(tx, s.blockID)
			if err != nil {
				return report, err
			}
			if stopped {
				report.Stopped = append(report.Stopped, s.Block)
			}
			continue
		}

		// The update skips a domain the block already has. The site then repeats
		// that domain, so delete it.
		updated, err := rowsChanged(tx.Exec("UPDATE OR IGNORE sites SET domain = ? WHERE id = ?", normalized, s.id))
		if err != nil {
			return report, fmt.Errorf("could not update site '%s' in block '%s': %w", s.Domain, s.Block, err)
		}
		if updated > 0 {
			report.Updated++
			continue
		}
		if _, err := tx.Exec("DELETE FROM sites WHERE id = ?", s.id); err != nil {
			return report, fmt.Errorf("could not merge site '%s' in block '%s': %w", s.Domain, s.Block, err)
		}
		report.Merged++
	}

	if err := tx.Commit(); err != nil {
		return report, fmt.Errorf("could not save normalized domains: %w", err)
	}
	return report, nil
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
