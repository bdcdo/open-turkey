// Open Turkey closes blocked programs such as browsers and other distracting
// apps by terminating their Linux processes.
//
// What is a process?
//
// Opening Firefox starts a process. Linux assigns it a process ID (PID), a
// number that identifies it uniquely among running processes.
//
// What is /proc?
//
// The kernel generates this virtual filesystem in real time. Each running
// process has a directory, /proc/[PID]/, with information about it. Two files
// are useful here.
//
// The comm file gives the short process name (up to 15 bytes), for example
// "firefox", "chrome" or "slack". The cmdline file holds the full command line,
// such as "/usr/bin/firefox --new-window", with NUL bytes separating arguments.
//
// How do signals terminate a process?
//
// Linux delivers signals through the kernel. SIGTERM (15) requests an orderly
// shutdown. The process can catch it, save data and exit. SIGKILL (9) forces
// termination and cannot be caught, ignored or blocked. Open Turkey uses SIGKILL
// because a browser with a blocked page open might ignore a polite request to
// quit. Unsaved work can be lost.
//
// Why run as root?
//
// An ordinary user generally has permission to terminate only their own
// processes. Open Turkey already runs as root to update /etc/hosts and iptables,
// so it can terminate processes owned by other users too.
//
// # Precautions
//
// Always skip PID 1 (init or systemd), the ancestor of other processes, because
// losing it would disrupt the entire system. Skip Open Turkey's own PID so
// enforcement can continue. A process can exit while we inspect it, either on
// its own or because the user closed it. Ignore individual errors from these
// races and continue scanning.
package blocker

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// KillBlocked scans running processes and terminates matches for processNames,
// for example ["firefox", "chrome", "slack", "discord"]. It returns the number
// of successful signals and an error if it cannot read /proc.
//
//	killed, err := blocker.KillBlocked([]string{"firefox", "chrome"})
//	fmt.Printf("Processes terminated: %d\n", killed)
func KillBlocked(processNames []string) (int, error) {
	// An empty list requires no action. Report zero processes and no error.
	if len(processNames) == 0 {
		return 0, nil
	}

	// Read /proc. Numeric entries such as "1234" represent processes. Named
	// entries such as "cpuinfo" contain other system information.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		// Failure to read /proc can indicate a missing proc filesystem, which is
		// unusual on Linux.
		return 0, err
	}

	// Getpid identifies this instance of Open Turkey so we can skip it.
	selfPID := os.Getpid()

	// Count successful terminations.
	killed := 0

	// Look for process IDs among the /proc entries.
	for _, entry := range entries {
		// Try converting each name to a number. For example, "1234" yields a PID
		// and "cpuinfo" fails conversion.
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			// Skip nonnumeric entries.
			continue
		}

		// Always spare PID 1 (init or systemd), the first process started by the
		// kernel and the ancestor of other processes. The system depends on it.
		if pid == 1 {
			continue
		}

		// Always spare this process so Open Turkey can keep enforcing blocks.
		if pid == selfPID {
			continue
		}

		// Check the process against the block list using the two strategies
		// below.
		if matchesBlockedProcess(pid, processNames) {
			// Ask the kernel to send SIGKILL (signal 9). The matching process
			// cannot intercept or ignore it.
			err := syscall.Kill(pid, syscall.SIGKILL)
			if err != nil {
				// The process may already have exited between the directory scan
				// and the signal. Ignore individual failures and move on.
				continue
			}
			// Count the successful signal.
			killed++
		}
	}

	// Return the count. Processes disappearing during a scan are normal and
	// should not cause the whole operation to fail.
	return killed, nil
}

// matchesBlockedProcess checks a PID against blocked names using two sources.
//
// The short name in /proc/[pid]/comm is quick to read and works well for names
// like firefox, firefox-esr and chrome. Names longer than 15 bytes may be
// truncated.
//
// The full command line in /proc/[pid]/cmdline includes paths and arguments. For
// example, comm might say "python3" while cmdline reveals "/usr/bin/python3
// /opt/slack/slack".
func matchesBlockedProcess(pid int, processNames []string) bool {
	// Build the base path, for example "/proc/1234".
	pidPath := "/proc/" + strconv.Itoa(pid)

	// First check comm. It contains the short name without paths or arguments,
	// often with a trailing newline, for example "firefox\n".
	commBytes, err := os.ReadFile(pidPath + "/comm")
	if err == nil {
		// TrimSpace removes surrounding whitespace, turning "firefox\n" into
		// "firefox".
		comm := strings.TrimSpace(string(commBytes))

		// EqualFold treats "Firefox", "FIREFOX" and "firefox" as the same name.
		for _, name := range processNames {
			if strings.EqualFold(comm, name) {
				return true
			}
		}
	}
	// If comm cannot be read, the process may have exited. Try the other source
	// anyway.

	// Next check cmdline. Linux separates command-line arguments with NUL bytes.
	// For example, "/usr/bin/firefox", "--new-window" and "https://google.com"
	// would be separated by NULs.
	cmdlineBytes, err := os.ReadFile(pidPath + "/cmdline")
	if err != nil {
		// An unreadable command line may indicate an exited process. Without a
		// confirmed match, return false.
		return false
	}

	// Convert bytes to a string and split on NUL to get arguments such as
	// ["/usr/bin/firefox", "--new-window", "https://google.com"].
	cmdline := string(cmdlineBytes)
	args := strings.Split(cmdline, "\x00")

	// Check every argument against every blocked name. A substring search finds
	// "firefox" inside "/usr/bin/firefox". Lowercase both strings to ignore
	// case.
	for _, arg := range args {
		// Skip empty arguments, including a possible empty string after the
		// final NUL.
		if arg == "" {
			continue
		}
		argLower := strings.ToLower(arg)
		for _, name := range processNames {
			if strings.Contains(argLower, strings.ToLower(name)) {
				return true
			}
		}
	}

	// Neither source matched a blocked name.
	return false
}
