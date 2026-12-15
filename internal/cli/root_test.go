package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/db"
	"github.com/brunodcdo/open-turkey/internal/lock"
	"github.com/spf13/cobra"
)

// useTestDB points the commands at a temporary database with an empty
// block, an inactive block, an active unlocked block and an active locked
// block. It closes its own connection so that only the command under test
// holds the database open.
func useTestDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blocks.db")
	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBlock("empty"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"inactive", "unlocked", "locked"} {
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
	if err := database.ActivateBlock("locked", true, lock.MinLockChars); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	previous := dbPath
	dbPath = path
	t.Cleanup(func() { dbPath = previous })
	return path
}

// runCommand runs the CLI with args and input as Execute would, but returns
// the error instead of exiting. If a command called os.Exit, the test binary
// would stop here. It also returns what Cobra wrote.
func runCommand(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetArgs(args)
	rootCmd.SetIn(strings.NewReader(input))
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetIn(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		// A process runs one command, but the tests reuse rootCmd. Undo what
		// PersistentPreRun set during this run.
		resetSilenceUsage(rootCmd)
	})
	err := rootCmd.Execute()
	return out.String(), err
}

func resetSilenceUsage(cmd *cobra.Command) {
	cmd.SilenceUsage = false
	for _, child := range cmd.Commands() {
		resetSilenceUsage(child)
	}
}

// TestFailingCommandsReturnErrors runs commands that fail after opening the
// database. Each must return its error, and the deferred Close must run.
// SQLite removes the write-ahead log when the last connection closes, so a
// leftover -wal file means a command exited with the database still open.
// None of these commands reaches the enforcement layers, so the test does not
// touch the system.
func TestFailingCommandsReturnErrors(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"block", "create", "inactive"}, "already exists"},
		{[]string{"block", "add-site", "missing", "example.org"}, "was not found"},
		{[]string{"block", "add-app", "locked", "discord"}, "open-turkey unlock"},
		{[]string{"block", "remove-site", "inactive", "example.org"}, "was not found in block"},
		{[]string{"block", "remove-app", "locked", "discord"}, "open-turkey unlock"},
		{[]string{"block", "info", "missing"}, "was not found"},
		{[]string{"block", "remove", "unlocked"}, "Deactivate it first"},
		{[]string{"start", "empty"}, "has no sites or apps"},
		{[]string{"start", "locked"}, "already active"},
		{[]string{"stop", "inactive"}, "is inactive"},
		{[]string{"stop", "locked"}, "open-turkey unlock"},
		{[]string{"unlock", "unlocked"}, "open-turkey stop"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			path := useTestDB(t)
			out, err := runCommand(t, "", tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("returned %v, want an error containing %q", err, tc.message)
			}
			// Execute prints the error once. Cobra prints neither the error nor
			// the usage for a failure while running.
			if strings.Contains(out, "Error:") || strings.Contains(out, "Usage:") {
				t.Errorf("Cobra printed:\n%s", out)
			}
			if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("database left open: %v", err)
			}
		})
	}
}

func TestWrongUnlockAnswerReturnsUnlockFailed(t *testing.T) {
	path := useTestDB(t)
	if _, err := runCommand(t, "wrong\n", "unlock", "locked"); !errors.Is(err, errUnlockFailed) {
		t.Fatalf("wrong answer returned %v", err)
	}
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("database left open: %v", err)
	}

	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if detail, err := database.GetBlock("locked"); err != nil || !detail.Active || !detail.Locked {
		t.Fatalf("wrong answer changed the block: %+v, %v", detail, err)
	}
}

func TestWrongArgumentsStillShowUsage(t *testing.T) {
	out, err := runCommand(t, "", "stop")
	if err == nil || !strings.Contains(out, "Usage:") || strings.Contains(out, "Error:") {
		t.Fatalf("returned %v and printed:\n%s", err, out)
	}
}

func TestPrintError(t *testing.T) {
	for err, want := range map[error]string{
		errUnlockFailed:                   "Unlock failed. The block remains active and locked.\n",
		fmt.Errorf("block 'x' is locked"): "Error: block 'x' is locked\n",
	} {
		var out bytes.Buffer
		printError(&out, err)
		if out.String() != want {
			t.Errorf("printError(%v) wrote %q, want %q", err, out.String(), want)
		}
	}
}
