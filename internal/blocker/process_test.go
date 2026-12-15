package blocker

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func makeFakeProcEntry(t *testing.T, root string, pid int, comm, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestKillBlocked(t *testing.T) {
	root := t.TempDir()
	origProc := procDir
	origKill := killProcess
	procDir = root
	t.Cleanup(func() {
		procDir = origProc
		killProcess = origKill
	})

	// Non-PID entry should be ignored.
	if err := os.WriteFile(filepath.Join(root, "cpuinfo"), []byte("processor: 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// PID 1 and self PID must always be spared even if their name matches.
	makeFakeProcEntry(t, root, 1, "discord\n", "/usr/bin/discord\x00")
	makeFakeProcEntry(t, root, os.Getpid(), "discord\n", "/usr/bin/discord\x00")

	// Matching by comm (case-insensitive).
	makeFakeProcEntry(t, root, 100, "Discord\n", "/opt/app/bin\x00")
	// Matching by cmdline substring (case-insensitive).
	makeFakeProcEntry(t, root, 200, "python3\n", "/usr/bin/python3\x00/opt/Slack/slack\x00--hidden\x00")
	// Matching in a long cmdline (> 8 KiB) to exercise readProcFile fallback.
	longCmdline := "/usr/bin/node\x00" + strings.Repeat("a", 9000) + "\x00/opt/telegram-desktop/bin\x00"
	makeFakeProcEntry(t, root, 300, "node\n", longCmdline)
	// Non-matching process.
	makeFakeProcEntry(t, root, 400, "vim\n", "/usr/bin/vim\x00notes.txt\x00")

	var killedPIDs []int
	killProcess = func(pid int) error {
		killedPIDs = append(killedPIDs, pid)
		return nil
	}

	n, err := KillBlocked([]string{"DISCORD", "slack", "telegram"})
	if err != nil {
		t.Fatalf("KillBlocked error: %v", err)
	}
	if n != 3 {
		t.Fatalf("KillBlocked returned %d, want 3", n)
	}
	sort.Ints(killedPIDs)
	want := []int{100, 200, 300}
	if !reflect.DeepEqual(killedPIDs, want) {
		t.Fatalf("killed PIDs = %v, want %v", killedPIDs, want)
	}
}

func BenchmarkKillBlocked500Procs(b *testing.B) {
	root := b.TempDir()
	origProc := procDir
	origKill := killProcess
	procDir = root
	killProcess = func(pid int) error { return nil }
	b.Cleanup(func() {
		procDir = origProc
		killProcess = origKill
	})

	for pid := 100; pid < 600; pid++ {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte("worker\n"), 0644); err != nil {
			b.Fatal(err)
		}
		cmd := fmt.Sprintf("/usr/bin/worker\x00--id=%d\x00--config=/etc/worker.conf\x00", pid)
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmd), 0644); err != nil {
			b.Fatal(err)
		}
	}

	targets := []string{"discord", "slack", "telegram", "steam", "spotify"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		killed, err := KillBlocked(targets)
		if err != nil || killed != 0 {
			b.Fatalf("unexpected result: killed=%d err=%v", killed, err)
		}
	}
}
