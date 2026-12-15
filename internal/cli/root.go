// Package cli defines Open Turkey's command-line interface with Cobra.
//
// Cobra organizes a CLI into commands with subcommands, flags and arguments. For
// example, in "open-turkey block create social-media", open-turkey is the root
// command, block is a subcommand, create is its child and social-media is an
// argument.
//
// This file defines the root command and the Execute function that starts it.
package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// rootCmd is the parent of all top-level commands, including block and start.
// When called without arguments, Cobra automatically displays its help.
var rootCmd = &cobra.Command{
	Use:   "open-turkey",
	Short: "Block distracting websites and apps on Linux from the command line",
}

// Execute runs the root Cobra command. The main function calls this CLI entry
// point. If a command fails, print the error to stderr and exit with status 1.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
