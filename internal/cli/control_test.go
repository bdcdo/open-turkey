package cli

import (
	"bytes"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/db"
	"github.com/brunodcdo/open-turkey/internal/lock"
	"github.com/brunodcdo/open-turkey/internal/lock/locktest"
)

func TestLockCharsToSave(t *testing.T) {
	for _, tc := range []struct {
		useLock, lockCharsSet bool
		lockChars, want       int
		valid                 bool
	}{
		{false, false, lock.DefaultLockChars, 0, true},
		{true, false, lock.DefaultLockChars, lock.DefaultLockChars, true},
		{true, true, 500, 500, true},
		{false, true, 500, 0, false},
	} {
		got, err := lockCharsToSave(tc.useLock, tc.lockCharsSet, tc.lockChars)
		if (err == nil) != tc.valid || got != tc.want {
			t.Errorf("lockCharsToSave(%v, %v, %d) = %d, %v", tc.useLock, tc.lockCharsSet, tc.lockChars, got, err)
		}
	}
}

// lockedBlock creates an active, locked block in a temporary database. The
// saved challenge length goes straight into SQLite, as older versions saved
// any --lock-chars value.
func lockedBlock(t *testing.T, name string, savedLockChars int) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blocks.db")
	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.CreateBlock(name); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.AddSites(name, []string{"instagram.com"}); err != nil {
		t.Fatal(err)
	}
	if err := database.ActivateBlock(name, true, lock.DefaultLockChars); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("UPDATE active_blocks SET lock_chars = ?", savedLockChars); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestUnlockBlock(t *testing.T) {
	const name = "social media"
	for _, saved := range []int{lock.MinLockChars, 150, lock.MaxLockChars, -5, 0, lock.MaxLockChars + 1, 1 << 40} {
		length := lock.UsableLength(saved)
		t.Run(fmt.Sprint(saved), func(t *testing.T) {
			database := lockedBlock(t, name, saved)

			// A wrong answer keeps the block active and locked, and the lock
			// still rejects edits.
			var out bytes.Buffer
			wrong := func(c string) string { return c[:len(c)-1] }
			unlocked, err := unlockBlock(database, name, locktest.Answer(&out, wrong), &out)
			if err != nil || unlocked {
				t.Fatalf("wrong answer returned %v, %v", unlocked, err)
			}
			if note := strings.Contains(out.String(), "Note: the saved challenge length"); note != (length != saved) {
				t.Errorf("note about the saved length shown: %v, output:\n%s", note, out.String())
			}
			if !strings.Contains(out.String(), fmt.Sprintf("(%d characters)", length)) {
				t.Errorf("expected a %d-character challenge, output:\n%s", length, out.String())
			}
			detail, err := database.GetBlock(name)
			if err != nil {
				t.Fatal(err)
			}
			if !detail.Active || !detail.Locked || detail.LockChars != saved {
				t.Fatalf("wrong answer changed the block to %+v", detail)
			}
			if _, err := database.RemoveSites(name, []string{"instagram.com"}); err == nil || !strings.Contains(err.Error(), "open-turkey unlock") {
				t.Fatalf("locked block accepted an edit: %v", err)
			}

			// The exact answer deactivates the block and allows edits again.
			out.Reset()
			right := func(c string) string { return c }
			unlocked, err = unlockBlock(database, name, locktest.Answer(&out, right), &out)
			if err != nil || !unlocked {
				t.Fatalf("exact answer returned %v, %v, output:\n%s", unlocked, err, out.String())
			}
			if active, err := database.IsBlockActive(name); err != nil || active {
				t.Fatalf("block still active after unlock: %v, %v", active, err)
			}
			if _, err := database.RemoveSites(name, []string{"instagram.com"}); err != nil {
				t.Fatalf("edit after unlock: %v", err)
			}
		})
	}
}

func TestUnlockBlockRequiresActiveLockedBlock(t *testing.T) {
	database := lockedBlock(t, "locked", lock.DefaultLockChars)
	for _, name := range []string{"inactive", "unlocked"} {
		if err := database.CreateBlock(name); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := database.AddSites(name, []string{"example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.ActivateBlock("unlocked", false, 0); err != nil {
		t.Fatal(err)
	}
	for name, message := range map[string]string{
		"missing":  "was not found",
		"inactive": "is inactive",
		"unlocked": "open-turkey stop",
	} {
		var out bytes.Buffer
		unlocked, err := unlockBlock(database, name, strings.NewReader("\n"), &out)
		if unlocked || err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("unlockBlock(%q) = %v, %v", name, unlocked, err)
		}
		if out.Len() != 0 {
			t.Errorf("unlockBlock(%q) showed a challenge:\n%s", name, out.String())
		}
	}
}

// TestStaleUnlockKeepsNewActivation reproduces two terminals. Terminal A shows
// a challenge. While the user types it, terminal B completes its own unlock and
// starts the block again, with or without a new lock. Typing A's old challenge
// must not end B's activation.
func TestStaleUnlockKeepsNewActivation(t *testing.T) {
	const name = "work"
	for _, relock := range []bool{true, false} {
		database := lockedBlock(t, name, lock.DefaultLockChars)
		right := func(c string) string { return c }

		var outA bytes.Buffer
		answerA := func(challenge string) string {
			var outB bytes.Buffer
			unlocked, err := unlockBlock(database, name, locktest.Answer(&outB, right), &outB)
			if err != nil || !unlocked {
				t.Fatalf("terminal B unlock returned %v, %v", unlocked, err)
			}
			lockChars := 0
			if relock {
				lockChars = lock.MaxLockChars
			}
			if err := database.ActivateBlock(name, relock, lockChars); err != nil {
				t.Fatal(err)
			}
			return challenge
		}
		unlocked, err := unlockBlock(database, name, locktest.Answer(&outA, answerA), &outA)
		if unlocked || err == nil || !strings.Contains(err.Error(), "started again") {
			t.Errorf("relock=%v: stale unlock returned %v, %v", relock, unlocked, err)
		}

		detail, err := database.GetBlock(name)
		if err != nil {
			t.Fatal(err)
		}
		if !detail.Active || detail.Locked != relock || (relock && detail.LockChars != lock.MaxLockChars) {
			t.Errorf("relock=%v: stale unlock changed the new activation to %+v", relock, detail)
		}
	}
}
