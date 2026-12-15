// The daemon command starts the Open Turkey background service.
//
// What is a daemon?
//
// A daemon is a Linux process that runs in the background without direct user
// interaction. It keeps watch even when nobody is looking. Examples include sshd
// for remote SSH connections, nginx for web traffic and systemd for managing
// other services.
//
// Why does Open Turkey need a daemon?
//
// Without ongoing checks, someone could edit /etc/hosts, flush iptables rules
// with "iptables -F", delete browser policy files or reboot to clear temporary
// rules. The daemon checks each layer regularly and restores missing rules,
// including changes caused by system updates. Think of a guard on patrol who
// locks any doors left open.
//
// # How to run it
//
// Normally systemd starts the command using a unit file in /etc/systemd/system/.
// For manual debugging, run
//
//	sudo open-turkey daemon
//
// For normal use, start the service and enable it at boot with
//
//	sudo systemctl start open-turkey
//	sudo systemctl enable open-turkey
package cli

import (
	"github.com/brunodcdo/open-turkey/internal/daemon"
	"github.com/spf13/cobra"
)

// daemonCmd starts the Open Turkey daemon. It monitors and reapplies blocks in a
// loop until it receives SIGTERM or SIGINT, encounters a fatal error or is
// killed externally. The internal/daemon package implements the loop. This
// command connects it to Cobra.
var daemonCmd = &cobra.Command{
	Use:   "daemon",
	Short: "Start the Open Turkey daemon (use systemd)",
	RunE: func(cmd *cobra.Command, args []string) error {
		// Run blocks until a shutdown signal or a fatal error ends the main
		// loop.
		return daemon.Run()
	},
}

// init registers daemon under rootCmd, making "open-turkey daemon" available. Go
// calls init automatically when it loads the package. Each file in cli can
// define its own init function and Go runs them all.
func init() {
	rootCmd.AddCommand(daemonCmd)
}
