// Package main is the entry point for Open Turkey, a command-line productivity
// blocker for Linux.
//
// Why keep main.go small?
//
// Separating responsibilities lets main.go focus on starting the application.
// Internal packages handle commands, flags and execution. This has three
// benefits.
//
//   - Testability. Each package can be tested in isolation without running the entire binary.
//   - Organization. Each package has a single responsibility.
//   - Encapsulation. The internal/ directory prevents external modules from importing implementation details by accident.
//
// The main function delegates to cli.Execute, which sets up and runs the root
// Cobra command.
package main

import (
	"github.com/brunodcdo/open-turkey/internal/cli"
)

// main starts Cobra through cli.Execute. Cobra processes the command-line
// arguments and reports command errors. The CLI exits with a nonzero status on
// failure.
func main() {
	cli.Execute()
}
