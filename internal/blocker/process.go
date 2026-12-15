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
	"bytes"
	"io"
	"os"
	"strings"
	"syscall"
)

// Package-level hooks let tests exercise /proc scanning against a temporary
// directory without sending real signals.
var (
	procDir     = "/proc"
	killProcess = func(pid int) error {
		return syscall.Kill(pid, syscall.SIGKILL)
	}
)

// KillBlocked scans running processes and terminates matches for processNames,
// for example ["firefox", "chrome", "slack", "discord"]. It returns the number
// of successful signals and an error if it cannot read /proc.
//
//	killed, err := blocker.KillBlocked([]string{"firefox", "chrome"})
//	fmt.Printf("Processes terminated: %d\n", killed)
func KillBlocked(processNames []string) (int, error) {
	targets := normalizeProcessTargets(processNames)
	if len(targets) == 0 {
		return 0, nil
	}

	// Open /proc and read raw entry names directly. Unlike os.ReadDir,
	// Readdirnames avoids allocating DirEntry structs and sorting hundreds of
	// entries we only need to scan once.
	dir, err := os.Open(procDir)
	if err != nil {
		return 0, err
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return 0, err
	}

	// Getpid identifies this instance of Open Turkey so we can skip it.
	selfPID := os.Getpid()

	// Reuse a single buffer across all /proc/[pid]/comm and /proc/[pid]/cmdline
	// reads to avoid per-file fstat and heap allocations from os.ReadFile.
	buf := make([]byte, 8192)
	killed := 0

	for _, name := range names {
		pid, ok := parsePID(name)
		if !ok {
			continue
		}

		// Always spare PID 1 (init or systemd) and this process itself.
		if pid == 1 || pid == selfPID {
			continue
		}

		pidPath := procDir + "/" + name
		if matchesBlockedProcess(pidPath, targets, buf) {
			if err := killProcess(pid); err != nil {
				// The process may already have exited between the scan and the
				// signal. Ignore individual failures and move on.
				continue
			}
			killed++
		}
	}

	return killed, nil
}

// NormalizeProcessName returns the form of a process name that blocking
// compares: lowercase, without surrounding whitespace, which no process name
// has. It returns "" for a blank name.
func NormalizeProcessName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func normalizeProcessTargets(processNames []string) [][]byte {
	if len(processNames) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(processNames))
	targets := make([][]byte, 0, len(processNames))
	for _, name := range processNames {
		lower := NormalizeProcessName(name)
		if lower == "" {
			continue
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		targets = append(targets, []byte(lower))
	}
	return targets
}

func parsePID(name string) (int, bool) {
	if len(name) == 0 {
		return 0, false
	}
	pid := 0
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		pid = pid*10 + int(c-'0')
	}
	return pid, true
}

// matchesBlockedProcess checks a PID against blocked names using /proc/[pid]/comm
// and /proc/[pid]/cmdline, reusing buf to minimize allocations.
func matchesBlockedProcess(pidPath string, targets [][]byte, buf []byte) bool {
	// First check comm (short process name, up to 15 bytes + newline).
	commBytes, err := readProcFile(pidPath+"/comm", buf)
	if err == nil {
		comm := bytes.TrimSpace(commBytes)
		if len(comm) > 0 {
			comm = toLowerBytes(comm)
			for _, target := range targets {
				if bytes.Equal(comm, target) {
					return true
				}
			}
		}
	}

	// Next check cmdline (NUL-separated arguments).
	cmdlineBytes, err := readProcFile(pidPath+"/cmdline", buf)
	if err != nil || len(cmdlineBytes) == 0 {
		return false
	}

	// Iterate NUL-separated arguments in place without allocating a []string.
	remaining := cmdlineBytes
	for len(remaining) > 0 {
		var arg []byte
		if idx := bytes.IndexByte(remaining, 0); idx >= 0 {
			arg = remaining[:idx]
			remaining = remaining[idx+1:]
		} else {
			arg = remaining
			remaining = nil
		}
		if len(arg) == 0 {
			continue
		}
		arg = toLowerBytes(arg)
		for _, target := range targets {
			if bytes.Contains(arg, target) {
				return true
			}
		}
	}

	return false
}

// readProcFile reads a small /proc virtual file into buf without calling Stat.
// Most /proc comm and cmdline files fit in a single Read; larger cmdlines fall
// back to io.ReadAll.
func readProcFile(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if n < len(buf) {
		return buf[:n], nil
	}

	rest, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if len(rest) == 0 {
		return buf[:n], nil
	}

	full := make([]byte, n+len(rest))
	copy(full, buf[:n])
	copy(full[n:], rest)
	return full, nil
}

// toLowerBytes lowercases ASCII bytes in place without allocating and falls
// back to bytes.ToLower for multi-byte UTF-8 input.
func toLowerBytes(b []byte) []byte {
	for _, c := range b {
		if c >= 0x80 {
			return bytes.ToLower(b)
		}
	}
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return b
}
