// Package blocker implements system-wide website and application blocking.
//
// How does /etc/hosts work?
//
// When a browser opens facebook.com, it needs the server's IP address, for
// example 157.240.1.35. Normally a DNS lookup asks a name server for that
// address. On a Linux system configured to check local files first, /etc/hosts
// acts like a local phone book. If the name is listed, the resolver uses its
// address without asking an external DNS server.
//
// Open Turkey maps blocked names to 0.0.0.0 so connections cannot reach the
// intended site. Using 127.0.0.1 would explicitly point to localhost, which
// might serve a confusing page from a local web server. The unspecified address
// 0.0.0.0 is intended to make the connection fail quickly.
//
// This affects browsers, mail clients and other applications that use the system
// resolver. Switching between browsers that honor /etc/hosts will not bypass it.
//
// How do we keep our entries separate?
//
// Markers identify the lines managed by Open Turkey.
//
//	# BEGIN OPEN-TURKEY
//	0.0.0.0 facebook.com
//	0.0.0.0 www.facebook.com
//	# END OPEN-TURKEY
//
// When clearing the block, remove the marked section and preserve the system
// entries outside it.
package blocker

import (
	"fmt"
	"os"
	"strings"
)

// hostsPath points to the standard Unix and Linux hosts file used by the local
// resolver.
const hostsPath = "/etc/hosts"

// beginMarker and endMarker delimit the section that Open Turkey owns. We can
// replace everything between them without removing unrelated mappings.
const (
	beginMarker = "# BEGIN OPEN-TURKEY"
	endMarker   = "# END OPEN-TURKEY"
)

// ApplyHosts blocks the supplied domains in /etc/hosts. It reads the current
// file, removes the previous Open Turkey section to prevent duplicates, builds
// the replacement mappings and writes the result with mode 0644.
//
// Each domain gets two entries.
//
//	0.0.0.0 example.com
//	0.0.0.0 www.example.com
//
// The resolver treats facebook.com and www.facebook.com as separate names.
// Blocking just one would leave the other accessible.
func ApplyHosts(domains []string) error {
	// Step 1. Read the current file to preserve system mappings such as
	// "127.0.0.1 localhost" and user-defined entries.
	content, err := os.ReadFile(hostsPath)
	if err != nil {
		return fmt.Errorf("could not read file %s: %w", hostsPath, err)
	}

	// Step 2. Remove the previous section so changing the list or applying it
	// twice does not duplicate entries.
	cleanContent := removeOpenTurkeySection(string(content))

	// Step 3. Build a section with two entries per domain, with and without the
	// www. prefix.
	var section strings.Builder
	section.WriteString(beginMarker + "\n")

	for _, domain := range domains {
		// Normalize inputs such as "https://example.com/" and "example.com/".
		domain = NormalizeDomain(domain)
		if domain == "" {
			continue
		}

		// Always include the normalized domain itself.
		section.WriteString(fmt.Sprintf("0.0.0.0 %s\n", domain))

		// Add the other form by removing an existing www. prefix or adding one
		// if absent.
		if strings.HasPrefix(domain, "www.") {
			// For www.facebook.com, also add facebook.com.
			withoutWWW := strings.TrimPrefix(domain, "www.")
			section.WriteString(fmt.Sprintf("0.0.0.0 %s\n", withoutWWW))
		} else {
			// For facebook.com, also add www.facebook.com.
			section.WriteString(fmt.Sprintf("0.0.0.0 www.%s\n", domain))
		}
	}

	section.WriteString(endMarker + "\n")

	// Step 4. Append the replacement section to the original entries. Separate
	// them with a newline if the original text lacked one.
	finalContent := cleanContent
	if !strings.HasSuffix(finalContent, "\n") && finalContent != "" {
		finalContent += "\n"
	}
	finalContent += section.String()

	// Step 5. Write the updated file. Mode 0644 gives the owner (root) read and
	// write permissions (4+2), and the group and everyone else read permission
	// (4).
	if err := os.WriteFile(hostsPath, []byte(finalContent), 0644); err != nil {
		return fmt.Errorf("could not write file %s: %w", hostsPath, err)
	}

	return nil
}

// RemoveHosts clears the Open Turkey section from /etc/hosts when blocking ends.
// Keep the rest of the file intact.
func RemoveHosts() error {
	// Step 1. Read the current contents.
	content, err := os.ReadFile(hostsPath)
	if err != nil {
		return fmt.Errorf("could not read file %s: %w", hostsPath, err)
	}

	// Step 2. Strip the Open Turkey section.
	cleanContent := removeOpenTurkeySection(string(content))

	// Step 3. Write back the remaining entries.
	if err := os.WriteFile(hostsPath, []byte(cleanContent), 0644); err != nil {
		return fmt.Errorf("could not write file %s: %w", hostsPath, err)
	}

	return nil
}

// IsHostsApplied checks for both Open Turkey markers and mappings for all
// expected domains with and without www. A missing entry returns false so the
// daemon can restore rules removed by a manual edit.
func IsHostsApplied(domains []string) bool {
	// A read error, for example a permission failure, means we cannot verify the
	// block. Treat it as missing.
	content, err := os.ReadFile(hostsPath)
	if err != nil {
		return false
	}

	text := string(content)

	// Check 1. Missing markers mean Open Turkey has not written this file yet or
	// someone removed its section.
	if !strings.Contains(text, beginMarker) || !strings.Contains(text, endMarker) {
		return false
	}

	// Check 2. Extract only the managed section. An entry elsewhere in the file
	// should not satisfy this check.
	section := extractOpenTurkeySection(text)

	// Check 3. Look for every expected domain.
	for _, domain := range domains {
		domain = NormalizeDomain(domain)
		if domain == "" {
			continue
		}

		// Look for the address and domain together to reduce false matches from
		// other hostnames containing the same domain.
		primaryEntry := fmt.Sprintf("0.0.0.0 %s", domain)
		if !strings.Contains(section, primaryEntry) {
			return false
		}

		// Also check the alternate spelling with or without www.
		if strings.HasPrefix(domain, "www.") {
			withoutWWW := strings.TrimPrefix(domain, "www.")
			alternateEntry := fmt.Sprintf("0.0.0.0 %s", withoutWWW)
			if !strings.Contains(section, alternateEntry) {
				return false
			}
		} else {
			wwwEntry := fmt.Sprintf("0.0.0.0 www.%s", domain)
			if !strings.Contains(section, wwwEntry) {
				return false
			}
		}
	}

	return true
}

// removeOpenTurkeySection strips the managed lines and both markers. ApplyHosts
// uses it before rewriting the section and RemoveHosts uses it to clear
// blocking.
//
// Scan line by line. Keep lines outside the section, start skipping at BEGIN and
// resume after END. This preserves the original system entries.
func removeOpenTurkeySection(content string) string {
	lines := strings.Split(content, "\n")
	var result []string

	// The inSection flag acts as a switch. Keep lines while false and skip them
	// while true.
	inSection := false

	for _, line := range lines {
		// Start skipping at the opening marker.
		if strings.TrimSpace(line) == beginMarker {
			inSection = true
			continue
		}

		// Resume keeping lines after the closing marker.
		if strings.TrimSpace(line) == endMarker {
			inSection = false
			continue
		}

		// Keep lines outside the managed section.
		if !inSection {
			result = append(result, line)
		}
	}

	// Join the remaining lines and strip extra trailing blank lines.
	finalText := strings.Join(result, "\n")
	finalText = strings.TrimRight(finalText, "\n")

	// Follow the Unix convention of ending a nonempty text file with a newline.
	if finalText != "" {
		finalText += "\n"
	}

	return finalText
}

// extractOpenTurkeySection returns only the text between the markers.
// IsHostsApplied uses it to check the domains under Open Turkey's control.
func extractOpenTurkeySection(content string) string {
	lines := strings.Split(content, "\n")
	var section []string
	inSection := false

	for _, line := range lines {
		if strings.TrimSpace(line) == beginMarker {
			inSection = true
			continue
		}
		if strings.TrimSpace(line) == endMarker {
			break // Stop at the end marker.
		}
		if inSection {
			section = append(section, line)
		}
	}

	return strings.Join(section, "\n")
}
