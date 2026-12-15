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
	"fmt"
	"net"
	"os/exec"
	"strings"
)

// chainName identifies our custom chain so anyone inspecting iptables can tell
// which application owns it.
const chainName = "OPEN-TURKEY"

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

// ApplyFirewall creates the OPEN-TURKEY chain if needed, flushes old rules and
// ensures OUTPUT jumps to it. It then resolves each domain, adds DROP rules for
// its IP addresses and blocks known DoH endpoints.
//
// The list of sites can change. Rebuilding the chain from scratch avoids having
// to calculate the difference between the current and desired rules.
func ApplyFirewall(domains []string) error {
	// Step 1. Create the chain with -N. Ignore the error returned when it
	// already exists.
	_ = runIptables("-N", chainName)

	// Step 2. Flush previous rules with -F. This leaves the chain itself intact
	// so we can rebuild it without duplicates.
	if err := runIptables("-F", chainName); err != nil {
		return fmt.Errorf("could not flush chain %s: %w", chainName, err)
	}

	// Step 3. Check for the jump with -C before inserting it with -I at the
	// beginning of OUTPUT. This avoids duplicate jumps on repeated calls.
	if err := runIptables("-C", "OUTPUT", "-j", chainName); err != nil {
		// Add the missing jump.
		if err := runIptables("-I", "OUTPUT", "-j", chainName); err != nil {
			return fmt.Errorf("could not insert a jump to chain %s in OUTPUT: %w", chainName, err)
		}
	}

	// Step 4. Resolve each domain, such as youtube.com, and add a DROP rule for
	// each IPv4 address. Packet filtering works with addresses and a domain can
	// resolve to several of them.
	for _, domain := range domains {
		domain = NormalizeDomain(domain)
		if domain == "" {
			continue
		}

		// LookupHost asks the resolver for all addresses associated with a name,
		// similar to looking it up with nslookup or dig.
		ips, err := net.LookupHost(domain)
		if err != nil {
			// An unavailable or invalid domain should not prevent us from
			// processing the rest of the list.
			continue
		}

		for _, ip := range ips {
			// Skip IPv6 addresses such as 2607:f8b0:4004::64, which contain a
			// colon. IPv4 addresses such as 142.250.80.46 do not. Only iptables
			// is used here.
			if strings.Contains(ip, ":") {
				continue
			}

			// Append (-A) a rule matching the destination IP (-d) and silently
			// discard matching packets (-j DROP).
			if err := runIptables("-A", chainName, "-d", ip, "-j", "DROP"); err != nil {
				return fmt.Errorf("could not block IP %s for domain %s: %w", ip, domain, err)
			}
		}
	}

	// Step 5. Block known DNS over HTTPS endpoints.
	if err := BlockDoH(); err != nil {
		return fmt.Errorf("could not block DoH servers: %w", err)
	}

	return nil
}

// RemoveFirewall removes the OUTPUT jump, flushes the custom chain and finally
// deletes it. Order matters because iptables refuses to delete a chain that
// still contains rules or is referenced by another chain.
//
// Cleanup is best effort and safe to repeat. For example, after a crash, the
// next run can call it even if some or all of the rules have already gone.
func RemoveFirewall() error {
	// Step 1. Delete the specified jump with -D. A missing rule is already in
	// the desired state.
	_ = runIptables("-D", "OUTPUT", "-j", chainName)

	// Step 2. Flush the chain before deleting it because iptables will not
	// delete a nonempty chain.
	_ = runIptables("-F", chainName)

	// Step 3. Delete the custom chain with -X. Built-in chains like INPUT,
	// OUTPUT and FORWARD cannot be deleted this way.
	_ = runIptables("-X", chainName)

	// Ignore cleanup failures because the relevant chain or rule may already be
	// absent.
	return nil
}

// IsFirewallApplied checks that OPEN-TURKEY exists and contains at least one
// rule. An empty chain provides no filtering. This check does not validate
// individual destinations.
func IsFirewallApplied() bool {
	// List the chain with -L. A missing chain causes an error. Numeric output
	// (-n) avoids reverse DNS lookups and speeds up the check.
	output, err := runIptablesOutput("-L", chainName, "-n")
	if err != nil {
		// A failed lookup usually means the chain does not exist.
		return false
	}

	// The first two lines are headers, for example
	//
	//     Chain OPEN-TURKEY (1 references)
	//     target     prot opt source     destination
	//
	// Any further line indicates a rule.
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return len(lines) > 2
}

// BlockDoH restricts access to common DNS over HTTPS servers. Browsers can query
// them on port 443 independently of the system resolver and /etc/hosts.
//
// Restricting all traffic to Google (8.8.8.8) or Cloudflare (1.1.1.1) could
// break name resolution for unrelated sites if either is the default resolver.
// Target TCP port 443 specifically so regular DNS on UDP and TCP port 53 remains
// available.
func BlockDoH() error {
	for _, ip := range dohServersIPv4 {
		// Append to OPEN-TURKEY (-A), match the server address (-d) and HTTPS
		// over TCP (-p tcp --dport 443), then discard the packet (-j DROP).
		err := runIptables("-A", chainName, "-d", ip, "-p", "tcp", "--dport", "443", "-j", "DROP")
		if err != nil {
			return fmt.Errorf("could not block DoH server %s: %w", ip, err)
		}
	}

	return nil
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
