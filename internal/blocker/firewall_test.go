package blocker

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func saveFirewallHooks(t *testing.T) {
	t.Helper()
	origExec := execIptables
	origOut := execIptablesOutput
	origRestore := execIptablesRestore
	origLookup := lookupDomainIPv4
	origResolv := resolvConfPath
	t.Cleanup(func() {
		execIptables = origExec
		execIptablesOutput = origOut
		execIptablesRestore = origRestore
		lookupDomainIPv4 = origLookup
		resolvConfPath = origResolv
		resolvedIPCacheMu.Lock()
		resolvedIPCache = make(map[string][]string)
		resolvedIPCacheMu.Unlock()
	})
}

func TestApplyFirewallBatchesRulesAndDeduplicates(t *testing.T) {
	saveFirewallHooks(t)

	var iptablesCalls [][]string
	var restoreScripts []string
	jumpExists := false

	execIptables = func(args ...string) error {
		cp := append([]string(nil), args...)
		iptablesCalls = append(iptablesCalls, cp)
		if len(args) >= 1 && args[0] == "-C" && !jumpExists {
			return errors.New("not found")
		}
		return nil
	}
	execIptablesRestore = func(script string) error {
		restoreScripts = append(restoreScripts, script)
		return nil
	}
	lookupDomainIPv4 = func(ctx context.Context, domain string, _ []string) ([]string, error) {
		switch domain {
		case "a.example.com":
			return []string{"93.184.216.34", "2606:2800:220:1::1", "0.0.0.0", "127.0.0.1"}, nil
		case "b.example.com":
			// Shares 93.184.216.34 with a.example.com.
			return []string{"93.184.216.34", "198.51.100.7"}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	}

	err := ApplyFirewall([]string{"https://A.Example.com/path", "b.example.com", "a.example.com", "203.0.113.5", "bad.invalid"})
	if err != nil {
		t.Fatalf("ApplyFirewall returned error: %v", err)
	}

	// Only a single -C check and a single iptables-restore commit.
	if len(iptablesCalls) != 1 || !reflect.DeepEqual(iptablesCalls[0], []string{"-C", "OUTPUT", "-j", chainName}) {
		t.Fatalf("unexpected iptables calls: %v", iptablesCalls)
	}
	if len(restoreScripts) != 1 {
		t.Fatalf("expected 1 iptables-restore call, got %d", len(restoreScripts))
	}

	script := restoreScripts[0]
	for _, want := range []string{
		"*filter\n",
		":OPEN-TURKEY - [0:0]\n",
		"-F OPEN-TURKEY\n",
		"-I OUTPUT 1 -j OPEN-TURKEY\n",
		"-A OPEN-TURKEY -d 198.51.100.7 -j DROP\n",
		"-A OPEN-TURKEY -d 203.0.113.5 -j DROP\n",
		"-A OPEN-TURKEY -d 93.184.216.34 -j DROP\n",
		"-A OPEN-TURKEY -d 1.1.1.1 -p tcp --dport 443 -j DROP\n",
		"COMMIT\n",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("restore script missing %q:\n%s", want, script)
		}
	}

	// Deduplication and filtering checks.
	if got := strings.Count(script, "93.184.216.34"); got != 1 {
		t.Errorf("expected deduplicated IP once, got %d:\n%s", got, script)
	}
	for _, forbidden := range []string{"0.0.0.0", "127.0.0.1", "2606:2800"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("restore script should not contain %q:\n%s", forbidden, script)
		}
	}

	// When the OUTPUT jump already exists, do not insert a duplicate jump.
	jumpExists = true
	restoreScripts = nil
	if err := ApplyFirewall([]string{"a.example.com"}); err != nil {
		t.Fatalf("second ApplyFirewall returned error: %v", err)
	}
	if strings.Contains(restoreScripts[0], "-I OUTPUT") {
		t.Errorf("unexpected duplicate OUTPUT jump:\n%s", restoreScripts[0])
	}
}

func TestApplyFirewallResolvesConcurrently(t *testing.T) {
	saveFirewallHooks(t)

	execIptables = func(args ...string) error { return nil }
	execIptablesRestore = func(script string) error { return nil }

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	lookupDomainIPv4 = func(ctx context.Context, domain string, _ []string) ([]string, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)
		return []string{"203.0.113.10"}, nil
	}

	domains := make([]string, 16)
	for i := range domains {
		domains[i] = "site" + string(rune('a'+i)) + ".example.com"
	}

	start := time.Now()
	if err := ApplyFirewall(domains); err != nil {
		t.Fatalf("ApplyFirewall error: %v", err)
	}
	elapsed := time.Since(start)

	if maxInFlight.Load() < 4 {
		t.Errorf("expected concurrent DNS resolution, max in-flight was %d", maxInFlight.Load())
	}
	// Serial would take >= 400ms; concurrent should finish well below 250ms.
	if elapsed > 250*time.Millisecond {
		t.Errorf("ApplyFirewall took %v; expected parallel DNS resolution", elapsed)
	}
}

func TestRemoveFirewallSkipsWhenChainMissing(t *testing.T) {
	saveFirewallHooks(t)

	var execCalls [][]string
	execIptablesOutput = func(args ...string) (string, error) {
		return "", errors.New("iptables: No chain/target/match by that name.")
	}
	execIptables = func(args ...string) error {
		execCalls = append(execCalls, append([]string(nil), args...))
		return nil
	}

	if err := RemoveFirewall(); err != nil {
		t.Fatalf("RemoveFirewall error: %v", err)
	}
	if len(execCalls) != 0 {
		t.Fatalf("expected 0 iptables cleanup calls when chain is missing, got %v", execCalls)
	}

	// When chain exists with two duplicate jumps, all jumps + -F + -X run.
	execIptablesOutput = func(args ...string) (string, error) {
		return "Chain OPEN-TURKEY (2 references)\ntarget prot opt source destination\n", nil
	}
	jumpsRemaining := 2
	execIptables = func(args ...string) error {
		execCalls = append(execCalls, append([]string(nil), args...))
		if len(args) > 0 && args[0] == "-D" {
			if jumpsRemaining > 0 {
				jumpsRemaining--
				return nil
			}
			return errors.New("Bad rule")
		}
		return nil
	}

	if err := RemoveFirewall(); err != nil {
		t.Fatalf("RemoveFirewall error: %v", err)
	}
	want := [][]string{
		{"-D", "OUTPUT", "-j", chainName},
		{"-D", "OUTPUT", "-j", chainName},
		{"-D", "OUTPUT", "-j", chainName},
		{"-F", chainName},
		{"-X", chainName},
	}
	if !reflect.DeepEqual(execCalls, want) {
		t.Fatalf("RemoveFirewall calls = %v, want %v", execCalls, want)
	}
}

func TestIsFirewallApplied(t *testing.T) {
	saveFirewallHooks(t)

	cases := []struct {
		name   string
		output string
		err    error
		want   bool
	}{
		{
			name:   "active chain with rules",
			output: "Chain OPEN-TURKEY (1 references)\ntarget     prot opt source               destination\nDROP       all  --  0.0.0.0/0            1.1.1.1\n",
			want:   true,
		},
		{
			name:   "unreferenced chain after OUTPUT flush",
			output: "Chain OPEN-TURKEY (0 references)\ntarget     prot opt source               destination\nDROP       all  --  0.0.0.0/0            1.1.1.1\n",
			want:   false,
		},
		{
			name:   "empty chain",
			output: "Chain OPEN-TURKEY (1 references)\ntarget     prot opt source               destination\n",
			want:   false,
		},
		{
			name: "missing chain",
			err:  errors.New("no chain"),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			execIptablesOutput = func(args ...string) (string, error) {
				return tc.output, tc.err
			}
			if got := IsFirewallApplied(); got != tc.want {
				t.Errorf("IsFirewallApplied() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadExternalNameservers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	content := strings.Join([]string{
		"# systemd-resolved stub",
		"nameserver 127.0.0.53",
		"nameserver 127.0.0.1",
		"nameserver ::1",
		"nameserver 0.0.0.0",
		"nameserver 192.168.1.1",
		"nameserver 8.8.8.8",
		"search local",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	got := readExternalNameservers(path)
	want := []string{"192.168.1.1", "8.8.8.8"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("readExternalNameservers() = %v, want %v", got, want)
	}
}

func TestQueryDNSA(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	go func() {
		buf := make([]byte, 512)
		n, addr, err := pc.ReadFrom(buf)
		if err != nil || n < 12 {
			return
		}
		req := buf[:n]
		// Build a valid DNS response with 2 A answers (one real IP, one 0.0.0.0)
		// using a compression pointer (0xc0 0x0c) back to the question name.
		resp := make([]byte, 0, n+32)
		resp = append(resp, req...)
		binary.BigEndian.PutUint16(resp[2:4], 0x8180) // QR=1, RD=1, RA=1, NOERROR
		binary.BigEndian.PutUint16(resp[6:8], 2)      // ANCOUNT=2
		// Answer 1: 93.184.216.34
		resp = append(resp,
			0xc0, 0x0c, // pointer to QNAME at offset 12
			0x00, 0x01, // TYPE A
			0x00, 0x01, // CLASS IN
			0x00, 0x00, 0x00, 0x3c, // TTL 60
			0x00, 0x04, // RDLENGTH 4
			93, 184, 216, 34,
		)
		// Answer 2: 0.0.0.0 (should be filtered out)
		resp = append(resp,
			0xc0, 0x0c,
			0x00, 0x01,
			0x00, 0x01,
			0x00, 0x00, 0x00, 0x3c,
			0x00, 0x04,
			0, 0, 0, 0,
		)
		_, _ = pc.WriteTo(resp, addr)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	ips, err := queryDNSA(ctx, pc.LocalAddr().String(), "example.com")
	if err != nil {
		t.Fatalf("queryDNSA failed: %v", err)
	}
	want := []string{"93.184.216.34"}
	if !reflect.DeepEqual(ips, want) {
		t.Fatalf("queryDNSA() = %v, want %v", ips, want)
	}
}
