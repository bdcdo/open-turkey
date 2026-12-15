// Open Turkey uses iptables to block websites at the network layer on Linux.
//
// What is iptables?
//
// The iptables tool configures the Linux kernel's packet filtering rules. Like a
// doorman with a guest list, the filter decides which packets may enter or leave
// the computer.
//
// How are the rules organized?
//
// iptables groups rules into tables and chains. In the default filter table, a
// custom OPEN-TURKEY chain keeps the application's rules separate from the
// system's own rules. The OUTPUT chain handles locally generated traffic,
// including packets sent when someone visits a website. A jump at the start of
// OUTPUT directs outgoing packets through OPEN-TURKEY.
//
// What does DROP mean?
//
// DROP silently discards a packet. The server never receives the request and the
// browser may wait for a timeout. REJECT would report an error immediately. The
// intent behind DROP is to make a blocked connection less obvious and harder to
// work around.
//
// Why restrict DNS over HTTPS (DoH)?
//
// Browsers such as Chrome and Firefox can send DNS requests directly over HTTPS
// and bypass the system resolver and /etc/hosts. The firewall restricts HTTPS
// traffic to known Cloudflare, Google and Quad9 DoH endpoints on port 443.
//
// # IPv4 limitation
//
// This implementation uses iptables and covers IPv4 addresses such as
// 192.168.1.1. Sites reachable over IPv6 (for example, 2001:db8::1) may still be
// accessible through that protocol. Supporting IPv6 would require additional
// rules, for example through ip6tables, which this version leaves for future
// work.
package blocker

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/brunodcdo/open-turkey/internal/rules"
)

// chainName identifies our custom chain so anyone inspecting iptables can tell
// which application owns it.
const chainName = "OPEN-TURKEY"

const (
	// maxDNSWorkers bounds concurrent DNS lookups during ApplyFirewall so large
	// blocklists resolve in parallel without overwhelming the local resolver.
	maxDNSWorkers = 16

	// dnsLookupTimeout caps how long a single slow or unreachable domain can
	// stall firewall updates.
	dnsLookupTimeout = 3 * time.Second

	// maxJumpCleanups bounds duplicate OUTPUT jump removal in RemoveFirewall.
	maxJumpCleanups = 16
)

// Package-level hooks allow unit tests to verify firewall batching and parallel
// DNS behavior without invoking system iptables or external DNS servers.
var (
	execIptables        = runIptables
	execIptablesOutput  = runIptablesOutput
	execIptablesRestore = runIptablesRestore
	lookupDomainIPv4    = defaultLookupIPv4
	resolvConfPath      = "/etc/resolv.conf"
)

// resolvedIPCache retains the last real IPv4 addresses resolved per domain for
// the lifetime of the process. If /etc/hosts already maps a blocked domain to
// 0.0.0.0 (for example when the daemon restores flushed iptables rules) and no
// external nameserver is reachable, the cache lets ApplyFirewall reapply real
// IPs instead of dropping nothing.
var (
	resolvedIPCacheMu sync.RWMutex
	resolvedIPCache   = make(map[string][]string)
	dnsQueryID        atomic.Uint32
)

// dohServersIPv4 lists IPv4 addresses of commonly used DNS over HTTPS providers.
// Block HTTPS on port 443 while leaving standard DNS on port 53 available.
var dohServersIPv4 = []string{
	// Cloudflare, a low-latency resolver used by Firefox.
	"1.1.1.1",
	"1.0.0.1",

	// Google Public DNS, a widely used resolver.
	"8.8.8.8",
	"8.8.4.4",

	// Quad9, a provider focused on security and privacy.
	"9.9.9.9",
	"149.112.112.112",
}

// Public firewall functions

// ApplyFirewall resolves all domains concurrently and atomically rebuilds the
// OPEN-TURKEY chain with a single iptables-restore --noflush transaction.
//
// Resolving before modifying iptables avoids leaving the chain empty while DNS
// requests are in flight, and batching all rules into one restore call avoids
// spawning one iptables subprocess per IP address.
func ApplyFirewall(domains []string) error {
	// Step 1. Resolve unique domains in parallel and deduplicate IPv4 targets.
	ips := resolveDomainsIPv4(domains)

	// Step 2. Check whether OUTPUT already jumps to OPEN-TURKEY so we only
	// insert the jump when missing and never create duplicates.
	hasJump := execIptables("-C", "OUTPUT", "-j", chainName) == nil

	// Step 3. Build one atomic iptables-restore script for the filter table.
	// Using --noflush preserves all other tables and chains (such as Docker or
	// ufw rules) while creating/flushing OPEN-TURKEY and loading every DROP
	// rule in a single kernel commit.
	script := buildFirewallRestoreScript(ips, !hasJump)

	if err := execIptablesRestore(script); err != nil {
		return fmt.Errorf("could not apply firewall rules for chain %s: %w", chainName, err)
	}

	return nil
}

// buildFirewallRestoreScript formats an iptables-restore --noflush payload that
// ensures OPEN-TURKEY exists, flushes its previous rules, optionally inserts
// the OUTPUT jump, and appends deduplicated IPv4 and DoH DROP rules.
func buildFirewallRestoreScript(ips []string, insertJump bool) string {
	var b strings.Builder
	// Rough preallocation: header + ~42 bytes per IP + 6 DoH rules.
	b.Grow(128 + len(ips)*48 + len(dohServersIPv4)*64)

	b.WriteString("*filter\n")
	b.WriteString(":")
	b.WriteString(chainName)
	b.WriteString(" - [0:0]\n")
	b.WriteString("-F ")
	b.WriteString(chainName)
	b.WriteByte('\n')

	if insertJump {
		b.WriteString("-I OUTPUT 1 -j ")
		b.WriteString(chainName)
		b.WriteByte('\n')
	}

	for _, ip := range ips {
		b.WriteString("-A ")
		b.WriteString(chainName)
		b.WriteString(" -d ")
		b.WriteString(ip)
		b.WriteString(" -j DROP\n")
	}

	for _, ip := range dohServersIPv4 {
		b.WriteString("-A ")
		b.WriteString(chainName)
		b.WriteString(" -d ")
		b.WriteString(ip)
		b.WriteString(" -p tcp --dport 443 -j DROP\n")
	}

	b.WriteString("COMMIT\n")
	return b.String()
}

// RemoveFirewall removes the OUTPUT jump, flushes the custom chain and finally
// deletes it. Order matters because iptables refuses to delete a chain that
// still contains rules or is referenced by another chain.
//
// If the OPEN-TURKEY chain does not exist, RemoveFirewall returns immediately
// without running cleanup commands. Cleanup is best effort and safe to repeat.
func RemoveFirewall() error {
	// Skip cleanup entirely when the custom chain is absent. Netfilter forbids
	// deleting a referenced chain, so a missing chain cannot have an active
	// OUTPUT jump either.
	if _, err := execIptablesOutput("-L", chainName, "-n"); err != nil {
		return nil
	}

	// Step 1. Delete any OUTPUT jump(s) to our chain. Looping cleans up
	// duplicates left by manual edits or earlier versions so -X succeeds.
	for i := 0; i < maxJumpCleanups; i++ {
		if err := execIptables("-D", "OUTPUT", "-j", chainName); err != nil {
			break
		}
	}

	// Step 2. Flush the chain before deleting it because iptables will not
	// delete a nonempty chain.
	_ = execIptables("-F", chainName)

	// Step 3. Delete the custom chain with -X. Built-in chains like INPUT,
	// OUTPUT and FORWARD cannot be deleted this way.
	_ = execIptables("-X", chainName)

	// Ignore cleanup failures because the relevant chain or rule may already be
	// absent.
	return nil
}

// IsFirewallApplied checks that OPEN-TURKEY exists, is still referenced (for
// example by OUTPUT) and contains at least one rule. An empty or unreferenced
// chain provides no filtering. This check does not validate individual
// destinations.
func IsFirewallApplied() bool {
	// List the chain with -L. A missing chain causes an error. Numeric output
	// (-n) avoids reverse DNS lookups and speeds up the check.
	output, err := execIptablesOutput("-L", chainName, "-n")
	if err != nil {
		// A failed lookup usually means the chain does not exist.
		return false
	}

	// The first two lines are headers, for example
	//
	//     Chain OPEN-TURKEY (1 references)
	//     target     prot opt source     destination
	//
	// Any further line indicates a rule. If OUTPUT was flushed, the header
	// reports "(0 references)" even when rules remain in the chain.
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) <= 2 {
		return false
	}
	if strings.Contains(lines[0], "(0 references)") {
		return false
	}
	return true
}

// BlockDoH restricts access to common DNS over HTTPS servers. Browsers can query
// them on port 443 independently of the system resolver and /etc/hosts.
//
// Restricting all traffic to Google (8.8.8.8) or Cloudflare (1.1.1.1) could
// break name resolution for unrelated sites if either is the default resolver.
// Target TCP port 443 specifically so regular DNS on UDP and TCP port 53 remains
// available.
func BlockDoH() error {
	var b strings.Builder
	b.Grow(64 + len(dohServersIPv4)*64)
	b.WriteString("*filter\n")
	for _, ip := range dohServersIPv4 {
		b.WriteString("-A ")
		b.WriteString(chainName)
		b.WriteString(" -d ")
		b.WriteString(ip)
		b.WriteString(" -p tcp --dport 443 -j DROP\n")
	}
	b.WriteString("COMMIT\n")

	if err := execIptablesRestore(b.String()); err != nil {
		return fmt.Errorf("could not block DoH servers: %w", err)
	}

	return nil
}

// Parallel DNS resolution helpers

// resolveDomainsIPv4 normalizes and deduplicates domains, resolves them
// concurrently with a bounded worker pool, and returns sorted unique IPv4
// addresses excluding unspecified (0.0.0.0) and loopback addresses.
func resolveDomainsIPv4(domains []string) []string {
	uniqueIPs := make(map[string]struct{})
	seenDomains := make(map[string]struct{}, len(domains))
	uniqueDomains := make([]string, 0, len(domains))

	for _, d := range domains {
		d = rules.NormalizeDomain(d)
		if d == "" {
			continue
		}
		// Fast path: IP literals need no DNS lookup.
		if ip := net.ParseIP(d); ip != nil {
			if ip4 := ip.To4(); ip4 != nil && !ip4.IsUnspecified() && !ip4.IsLoopback() {
				uniqueIPs[ip4.String()] = struct{}{}
			}
			continue
		}
		if _, dup := seenDomains[d]; dup {
			continue
		}
		seenDomains[d] = struct{}{}
		uniqueDomains = append(uniqueDomains, d)
	}

	if len(uniqueDomains) > 0 {
		// Read external nameservers once so workers do not re-read resolv.conf
		// per domain if /etc/hosts already maps blocked domains to 0.0.0.0.
		extServers := readExternalNameservers(resolvConfPath)

		workers := min(len(uniqueDomains), maxDNSWorkers)
		results := make([][]string, len(uniqueDomains))
		jobs := make(chan int, len(uniqueDomains))
		for i := range uniqueDomains {
			jobs <- i
		}
		close(jobs)

		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					ctx, cancel := context.WithTimeout(context.Background(), dnsLookupTimeout)
					ips, err := lookupDomainIPv4(ctx, uniqueDomains[idx], extServers)
					cancel()
					if err != nil || len(ips) == 0 {
						continue
					}
					results[idx] = ips
				}
			}()
		}
		wg.Wait()

		for _, list := range results {
			for _, raw := range list {
				ip := net.ParseIP(raw)
				if ip == nil {
					continue
				}
				ip4 := ip.To4()
				if ip4 == nil || ip4.IsUnspecified() || ip4.IsLoopback() {
					continue
				}
				uniqueIPs[ip4.String()] = struct{}{}
			}
		}
	}

	if len(uniqueIPs) == 0 {
		return nil
	}

	ips := make([]string, 0, len(uniqueIPs))
	for ip := range uniqueIPs {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	return ips
}

// defaultLookupIPv4 resolves a domain to usable IPv4 addresses. It tries the
// system resolver first; if /etc/hosts already maps the domain to 0.0.0.0, it
// queries external nameservers directly over UDP port 53 and finally falls back
// to the in-memory cache of earlier resolutions.
func defaultLookupIPv4(ctx context.Context, domain string, externalNameservers []string) ([]string, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, domain)
	if err == nil {
		if ips := filterUsableIPv4(addrs); len(ips) > 0 {
			cacheResolvedIPs(domain, ips)
			return ips, nil
		}
	}

	for _, ns := range externalNameservers {
		ips, qErr := queryDNSA(ctx, ns, domain)
		if qErr == nil && len(ips) > 0 {
			cacheResolvedIPs(domain, ips)
			return ips, nil
		}
	}

	if cached := getCachedResolvedIPs(domain); len(cached) > 0 {
		return cached, nil
	}

	return nil, err
}

func filterUsableIPv4(addrs []net.IPAddr) []string {
	var ips []string
	for _, addr := range addrs {
		ip4 := addr.IP.To4()
		if ip4 == nil || ip4.IsUnspecified() || ip4.IsLoopback() {
			continue
		}
		ips = append(ips, ip4.String())
	}
	return ips
}

func cacheResolvedIPs(domain string, ips []string) {
	resolvedIPCacheMu.Lock()
	resolvedIPCache[domain] = slices.Clone(ips)
	resolvedIPCacheMu.Unlock()
}

func getCachedResolvedIPs(domain string) []string {
	resolvedIPCacheMu.RLock()
	cached := slices.Clone(resolvedIPCache[domain])
	resolvedIPCacheMu.RUnlock()
	return cached
}

// readExternalNameservers returns non-loopback nameserver addresses listed in
// resolv.conf (skipping e.g. 127.0.0.53 which also consults /etc/hosts).
func readExternalNameservers(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var servers []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		servers = append(servers, ip.String())
	}
	return servers
}

// queryDNSA sends a minimal RFC 1035 A-record query over UDP port 53 to server
// (an IP address or host:port) so /etc/hosts mappings are bypassed.
func queryDNSA(ctx context.Context, server, domain string) ([]string, error) {
	addr := server
	if _, _, err := net.SplitHostPort(server); err != nil {
		addr = net.JoinHostPort(server, "53")
	}

	id := uint16(dnsQueryID.Add(1))
	query, err := buildDNSAQuery(id, domain)
	if err != nil {
		return nil, err
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	if _, err := conn.Write(query); err != nil {
		return nil, err
	}

	resp := make([]byte, 4096)
	n, err := conn.Read(resp)
	if err != nil {
		return nil, err
	}

	return parseDNSAResponse(id, resp[:n])
}

func buildDNSAQuery(id uint16, domain string) ([]byte, error) {
	domain = strings.TrimSuffix(domain, ".")
	if domain == "" || len(domain) > 253 {
		return nil, fmt.Errorf("invalid domain %q", domain)
	}
	labels := strings.Split(domain, ".")
	buf := make([]byte, 0, 12+len(domain)+2+4)

	// Header: ID, Flags (RD=1), QDCOUNT=1, ANCOUNT=0, NSCOUNT=0, ARCOUNT=0.
	header := [12]byte{}
	binary.BigEndian.PutUint16(header[0:2], id)
	binary.BigEndian.PutUint16(header[2:4], 0x0100)
	binary.BigEndian.PutUint16(header[4:6], 1)
	buf = append(buf, header[:]...)

	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return nil, fmt.Errorf("invalid DNS label in %q", domain)
		}
		buf = append(buf, byte(len(label)))
		buf = append(buf, label...)
	}
	// Root label terminator, QTYPE=A (1), QCLASS=IN (1).
	buf = append(buf, 0, 0, 1, 0, 1)
	return buf, nil
}

func parseDNSAResponse(expectedID uint16, msg []byte) ([]string, error) {
	if len(msg) < 12 {
		return nil, fmt.Errorf("DNS response too short")
	}
	if binary.BigEndian.Uint16(msg[0:2]) != expectedID {
		return nil, fmt.Errorf("DNS response ID mismatch")
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	// Require QR=1 (response) and RCODE=0 (NOERROR).
	if flags&0x8000 == 0 || flags&0x000f != 0 {
		return nil, fmt.Errorf("DNS error flags 0x%04x", flags)
	}

	qdCount := int(binary.BigEndian.Uint16(msg[4:6]))
	anCount := int(binary.BigEndian.Uint16(msg[6:8]))
	off := 12

	for i := 0; i < qdCount; i++ {
		next, err := skipDNSName(msg, off)
		if err != nil || next+4 > len(msg) {
			return nil, fmt.Errorf("malformed DNS question")
		}
		off = next + 4
	}

	var ips []string
	for i := 0; i < anCount; i++ {
		next, err := skipDNSName(msg, off)
		if err != nil || next+10 > len(msg) {
			break
		}
		off = next
		rrType := binary.BigEndian.Uint16(msg[off : off+2])
		rrClass := binary.BigEndian.Uint16(msg[off+2 : off+4])
		rdLen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdLen > len(msg) {
			break
		}
		if rrType == 1 && rrClass == 1 && rdLen == 4 {
			ip := net.IPv4(msg[off], msg[off+1], msg[off+2], msg[off+3])
			if !ip.IsUnspecified() && !ip.IsLoopback() {
				ips = append(ips, ip.String())
			}
		}
		off += rdLen
	}
	return ips, nil
}

func skipDNSName(msg []byte, off int) (int, error) {
	for steps := 0; steps < len(msg); steps++ {
		if off >= len(msg) {
			return 0, fmt.Errorf("truncated DNS name")
		}
		length := int(msg[off])
		if length == 0 {
			return off + 1, nil
		}
		if length&0xc0 == 0xc0 {
			if off+1 >= len(msg) {
				return 0, fmt.Errorf("truncated DNS compression pointer")
			}
			return off + 2, nil
		}
		if length&0xc0 != 0 {
			return 0, fmt.Errorf("invalid DNS label length")
		}
		off += 1 + length
	}
	return 0, fmt.Errorf("DNS name loop")
}

// Internal firewall helpers

// runIptables executes iptables with the given arguments. Sharing this helper
// avoids duplicate code, centralizes error handling and captures stderr for
// diagnostics. The daemon normally runs as root through systemd or sudo because
// configuring iptables requires elevated privileges.
func runIptables(args ...string) error {
	cmd := exec.Command("iptables", args...)

	// iptables reports errors on stderr. Commands that modify rules normally
	// leave stdout empty.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		// Include the full command, any diagnostic text from stderr and the
		// underlying error to help debug failures.
		stderrStr := strings.TrimSpace(stderr.String())
		if stderrStr != "" {
			return fmt.Errorf(
				"iptables %s failed: %s (%w)",
				strings.Join(args, " "),
				stderrStr,
				err,
			)
		}
		return fmt.Errorf("iptables %s failed: %w", strings.Join(args, " "), err)
	}

	return nil
}

// runIptablesRestore feeds a complete rule script into iptables-restore
// --noflush so all rules in OPEN-TURKEY are applied in one atomic kernel
// transaction.
func runIptablesRestore(script string) error {
	cmd := exec.Command("iptables-restore", "--noflush")
	cmd.Stdin = strings.NewReader(script)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		stderrStr := strings.TrimSpace(stderr.String())
		if stderrStr != "" {
			return fmt.Errorf("iptables-restore --noflush failed: %s (%w)", stderrStr, err)
		}
		return fmt.Errorf("iptables-restore --noflush failed: %w", err)
	}

	return nil
}

// runIptablesOutput returns the command output when we need to read firewall
// state, for example to list the rules in a chain.
func runIptablesOutput(args ...string) (string, error) {
	cmd := exec.Command("iptables", args...)

	// CombinedOutput captures stdout and stderr together so we get the listing
	// on success and diagnostics on failure.
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf(
			"iptables %s failed: %s (%w)",
			strings.Join(args, " "),
			strings.TrimSpace(string(output)),
			err,
		)
	}

	return string(output), nil
}
