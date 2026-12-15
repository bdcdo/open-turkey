// Package cli defines Open Turkey's command-line interface with Cobra.
//
// Cobra organizes a CLI into commands with subcommands, flags and arguments. For
// example, in "open-turkey block create social-media", open-turkey is the root
// command, block is a subcommand, create is its child and social-media is an
// argument.
//
// This file defines the root command and the Execute function that starts it.
//
// Commands report failures by returning an error from RunE and never call
// os.Exit themselves. Deferred calls, such as closing the database, then run
// before Execute ends the process.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// rootCmd is the parent of all top-level commands, including block and start.
// When called without arguments, Cobra automatically displays its help.
//
// Execute prints errors itself, so Cobra must not print them a second time.
// Cobra still shows the usage for a wrong argument or flag, which it checks
// before PersistentPreRun. A command that fails while running gets only the
// error message. A subcommand that defines its own PersistentPreRun replaces
// this one and must set SilenceUsage itself.
var rootCmd = &cobra.Command{
	Use:           "open-turkey",
	Short:         "Block distracting websites and apps on Linux from the command line",
	SilenceErrors: true,
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
	},
}

// errUnlockFailed reports a wrong answer to the typing challenge. It is an
// expected outcome rather than a malfunction, so Execute prints it without the
// "Error: " prefix.
var errUnlockFailed = errors.New("Unlock failed. The block remains active and locked.")

// Execute runs the root Cobra command. The main function calls this CLI entry
// point. If a command fails, print the error to stderr and exit with status 1.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		printError(os.Stderr, err)
		os.Exit(1)
	}
}

// printError writes a failed command's error the way Execute reports it.
func printError(w io.Writer, err error) {
	if errors.Is(err, errUnlockFailed) {
		fmt.Fprintln(w, err)
		return
	}
	fmt.Fprintf(w, "Error: %v\n", err)
}
