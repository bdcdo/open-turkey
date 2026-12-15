package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// openPair opens the same database file twice. Each DB has its own connection
// pool, as the CLI and the daemon do in separate processes. The second one
// waits up to busyTimeout for the first.
func openPair(t *testing.T, busyTimeout time.Duration) (holder, writer *DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blocks.db")
	var err error
	if holder, err = OpenDB(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	if writer, err = openDB(path, busyTimeout); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	return holder, writer
}

// holdWriteLock starts a transaction on d that holds the write lock until the
// caller commits it or the test ends.
func holdWriteLock(t *testing.T, d *DB) *sql.Tx {
	t.Helper()
	tx, err := d.conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	if _, err := tx.Exec("INSERT INTO blocks (name) VALUES ('other')"); err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestEditWaitsForAnotherWriter holds a write transaction on one handle while
// another handle edits a block. The edit reads the lock state before it
// writes, so it must take the write lock when it begins and wait for the other
// writer, instead of failing with "database is locked".
func TestEditWaitsForAnotherWriter(t *testing.T) {
	const name = "work"
	holder, editor := openPair(t, defaultBusyTimeout)
	if err := holder.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	tx := holdWriteLock(t, holder)

	done := make(chan error, 1)
	go func() {
		_, _, _, err := editor.AddSites(name, []string{"example.com"})
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("the edit returned while another connection held the write lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the edit failed instead of waiting for the other writer: %v", err)
	}

	detail, err := holder.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(detail.Sites, []string{"example.com"}) {
		t.Errorf("sites = %v, want [example.com]", detail.Sites)
	}
}

// TestEveryPooledConnectionIsConfigured holds several connections from the
// pool at once, so database/sql must open new ones, and checks the settings
// that SQLite keeps per connection.
func TestEveryPooledConnectionIsConfigured(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	for i := range 4 {
		c, err := d.conn.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		var foreignKeys, busyTimeout int
		var journalMode string
		if err := c.QueryRowContext(ctx, `
			SELECT * FROM pragma_foreign_keys(), pragma_busy_timeout(), pragma_journal_mode()
		`).Scan(&foreignKeys, &busyTimeout, &journalMode); err != nil {
			t.Fatal(err)
		}
		if foreignKeys != 1 || busyTimeout <= 0 || journalMode != "wal" {
			t.Errorf("connection %d: foreign_keys=%d busy_timeout=%d journal_mode=%s", i, foreignKeys, busyTimeout, journalMode)
		}
	}
}

// TestRemoveBlockCascadesOnAnyConnection deletes a block while another
// connection is busy, so the DELETE runs on a second pooled connection. Its
// sites must go with it.
func TestRemoveBlockCascadesOnAnyConnection(t *testing.T) {
	d := newTestDB(t)
	const name = "work"
	if err := d.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := d.AddSites(name, []string{"example.com"}); err != nil {
		t.Fatal(err)
	}

	busy, err := d.conn.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if err := d.RemoveBlock(name); err != nil {
		t.Fatal(err)
	}

	var orphans int
	if err := busy.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM sites").Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Errorf("%d sites outlived their deleted block", orphans)
	}
}

// TestWriterGivesUpAfterBusyTimeout checks that the wait is bounded: a writer
// blocked by a transaction that never ends fails with "database is locked".
func TestWriterGivesUpAfterBusyTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	holder, writer := openPair(t, timeout)
	holdWriteLock(t, holder)

	start := time.Now()
	err := writer.CreateBlock("work")
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("expected a busy error, got %v", err)
	}
	if waited := time.Since(start); waited < timeout/2 {
		t.Errorf("gave up after %v, well before the %v timeout", waited, timeout)
	}
}
