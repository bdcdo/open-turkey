package blocker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func useTempHostsFile(t *testing.T, initial string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(path, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}
	orig := hostsPath
	hostsPath = path
	t.Cleanup(func() { hostsPath = orig })
	return path
}

func TestHostsApplyCheckRemove(t *testing.T) {
	initial := "127.0.0.1 localhost\n"
	path := useTempHostsFile(t, initial)

	// RemoveHosts on a clean file must not rewrite it.
	oldTime := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := RemoveHosts(); err != nil {
		t.Fatalf("RemoveHosts on clean file failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(oldTime) {
		t.Fatalf("RemoveHosts rewrote clean hosts file (mtime changed)")
	}

	// ApplyHosts deduplicates overlapping root/www inputs.
	domains := []string{"x.com.br", "www.x.com.br", "example.com", "example.com"}
	if err := ApplyHosts(domains); err != nil {
		t.Fatalf("ApplyHosts failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if got := strings.Count(text, "0.0.0.0 x.com.br\n"); got != 1 {
		t.Fatalf("expected 1 entry for x.com.br, got %d:\n%s", got, text)
	}
	if got := strings.Count(text, "0.0.0.0 www.x.com.br\n"); got != 1 {
		t.Fatalf("expected 1 entry for www.x.com.br, got %d:\n%s", got, text)
	}

	// ApplyHosts with the same domains skips rewriting identical content.
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := ApplyHosts(domains); err != nil {
		t.Fatalf("second ApplyHosts failed: %v", err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(oldTime) {
		t.Fatalf("ApplyHosts rewrote identical hosts file")
	}

	// IsHostsApplied must match exact lines: x.com must NOT match x.com.br.
	if !IsHostsApplied(domains) {
		t.Fatalf("expected IsHostsApplied(domains) to be true")
	}
	if IsHostsApplied([]string{"x.com"}) {
		t.Fatalf("expected IsHostsApplied([x.com]) to be false when only x.com.br is blocked")
	}

	// RemoveHosts restores the exact original content.
	if err := RemoveHosts(); err != nil {
		t.Fatalf("RemoveHosts failed: %v", err)
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(cleaned) != initial {
		t.Fatalf("cleaned hosts = %q, want %q", string(cleaned), initial)
	}
}

func BenchmarkIsHostsApplied500Domains(b *testing.B) {
	path := filepath.Join(b.TempDir(), "hosts")
	if err := os.WriteFile(path, []byte("127.0.0.1 localhost\n"), 0644); err != nil {
		b.Fatal(err)
	}
	orig := hostsPath
	hostsPath = path
	b.Cleanup(func() { hostsPath = orig })

	domains := make([]string, 500)
	for i := range domains {
		domains[i] = fmt.Sprintf("site-%04d.example.com", i)
	}
	if err := ApplyHosts(domains); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !IsHostsApplied(domains) {
			b.Fatal("expected IsHostsApplied to return true")
		}
	}
}
