// Open Turkey blocks sites through enterprise policies in Firefox, Chromium,
// Google Chrome and Brave.
//
// What are browser policies?
//
// IT administrators use system-wide JSON files to manage browsers across an
// organization. Policies can block sites, prevent extension installation,
// enforce proxy settings or disable private browsing. Browsers read these files
// automatically.
//
// Why use them?
//
// Users can disable an extension in browser settings. A managed policy remains
// in effect even in private browsing, and changing its root-owned file requires
// administrative privileges. Open Turkey runs its daemon as root so it can
// manage the policies directly without an extension.
//
// How does this work?
//
// Write JSON files in the system policy directories. Browsers pick them up at
// startup or when they refresh policies while running. Firefox uses
// WebsiteFilter and Chromium-based browsers use URLBlocklist. A matching URL
// leads to a page explaining that the organization has blocked the site.
//
// # File layout
//
// Firefox shares /etc/firefox/policies/policies.json across policies. Preserve
// other policies when updating the nested filter.
//
//	{ "policies": { "WebsiteFilter": { "Block": [...] } } }
//
// Chromium reads all JSON files under managed/, so Open Turkey can maintain its
// own file without merging other files.
//
//	{ "URLBlocklist": [...] }
//
// The three browsers use different paths.
//
//	/etc/chromium/policies/managed/open-turkey.json
//	/etc/opt/chrome/policies/managed/open-turkey.json
//	/etc/brave/policies/managed/open-turkey.json
//
// Older Brave versions read the Chromium directory, which the first file covers.
package blocker

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Browser policy paths. Firefox uses a shared file. Each Chromium-based browser
// has a managed directory where we can keep a separate file.
const (
	// firefoxPolicyPath is the system policy file that Firefox reads
	// automatically on Linux.
	firefoxPolicyPath = "/etc/firefox/policies/policies.json"

	// chromiumPolicyPath is our file in the directory where Chromium reads every
	// managed JSON policy.
	chromiumPolicyPath = "/etc/chromium/policies/managed/open-turkey.json"

	// chromePolicyPath uses Chrome's separate directory under /etc/opt/chrome.
	chromePolicyPath = "/etc/opt/chrome/policies/managed/open-turkey.json"

	// bravePolicyPath uses Brave's own directory with the Chromium policy
	// format. Older Brave releases also read Chromium's directory.
	bravePolicyPath = "/etc/brave/policies/managed/open-turkey.json"
)

// Public browser policy functions

// ApplyBrowserPolicies writes blocking rules for all supported browsers. Using a
// single pattern format once allowed subdomains such as folha.uol.com.br through
// in Brave and Chrome. Generate two sets instead.
//
// Firefox WebsiteFilter accepts match patterns like *://*.example.com/*. The
// scheme wildcard matches HTTP and HTTPS, *. matches subdomains and /* matches
// every path. See firefoxPatterns.
//
// Chromium, Chrome and Brave use URLBlocklist filters of the form
// [scheme://][.]host[:port][/path][@query]. They silently discard malformed
// wildcards like *://*.host/*. A bare example.com matches the root domain, all
// its subdomains and all paths. See chromiumFilters and
// https://www.chromium.org/administrators/url-blocklist-filter-format.
func ApplyBrowserPolicies(domains []string) error {
	// Step 1. Generate a separate set of patterns for each format.
	patterns := firefoxPatterns(domains)
	filters := chromiumFilters(domains)

	// Step 2. Use Firefox's nested WebsiteFilter policy.
	if err := applyFirefoxPolicy(patterns); err != nil {
		return fmt.Errorf("could not apply the Firefox policy: %w", err)
	}

	// Step 3. Write a dedicated Chromium file with URLBlocklist.
	if err := applyChromiumPolicy(chromiumPolicyPath, filters); err != nil {
		return fmt.Errorf("could not apply the Chromium policy: %w", err)
	}

	// Step 4. Chrome uses the Chromium format in its own directory.
	if err := applyChromiumPolicy(chromePolicyPath, filters); err != nil {
		return fmt.Errorf("could not apply the Google Chrome policy: %w", err)
	}

	// Step 5. Brave also uses Chromium's format in a separate directory.
	if err := applyChromiumPolicy(bravePolicyPath, filters); err != nil {
		return fmt.Errorf("could not apply the Brave policy: %w", err)
	}

	return nil
}

// RemoveBrowserPolicies removes blocking policies from all browsers.
//
// Firefox may share policies.json with unrelated policies. Delete the file if
// WebsiteFilter is its only policy. Otherwise remove just WebsiteFilter and save
// the remaining policies.
//
// Chromium, Chrome and Brave each use a separate open-turkey.json. Deleting that
// file leaves other managed files untouched.
func RemoveBrowserPolicies() error {
	// Step 1. Preserve unrelated Firefox policies during removal.
	if err := removeFirefoxPolicy(); err != nil {
		return fmt.Errorf("could not remove the Firefox policy: %w", err)
	}

	// Step 2. Delete our Chromium file. A missing file already satisfies the
	// request.
	if err := removePolicyFile(chromiumPolicyPath); err != nil {
		return fmt.Errorf("could not remove the Chromium policy: %w", err)
	}

	// Step 3. Remove the Google Chrome policy.
	if err := removePolicyFile(chromePolicyPath); err != nil {
		return fmt.Errorf("could not remove the Google Chrome policy: %w", err)
	}

	// Step 4. Remove the Brave policy.
	if err := removePolicyFile(bravePolicyPath); err != nil {
		return fmt.Errorf("could not remove the Brave policy: %w", err)
	}

	return nil
}

// IsBrowserPoliciesApplied checks every browser whose policy directory exists.
// Each applicable file must match the expected set. A single missing or changed
// policy returns false so the daemon can repair manual edits.
func IsBrowserPoliciesApplied(domains []string) bool {
	// Generate expected rules in both formats, just as ApplyBrowserPolicies
	// does.
	patterns := firefoxPatterns(domains)
	filters := chromiumFilters(domains)

	if len(patterns) == 0 || len(filters) == 0 {
		return false
	}

	// Check Firefox only if the policy directory exists. A missing directory may
	// mean the browser is absent.
	dirFirefox := filepath.Dir(firefoxPolicyPath)
	if directoryExists(dirFirefox) {
		if !checkFirefoxPolicy(patterns) {
			return false
		}
	}

	// Apply the same directory check to Chromium.
	dirChromium := filepath.Dir(chromiumPolicyPath)
	if directoryExists(dirChromium) {
		if !checkChromiumPolicy(chromiumPolicyPath, filters) {
			return false
		}
	}

	// Check Google Chrome.
	dirChrome := filepath.Dir(chromePolicyPath)
	if directoryExists(dirChrome) {
		if !checkChromiumPolicy(chromePolicyPath, filters) {
			return false
		}
	}

	// Check Brave.
	dirBrave := filepath.Dir(bravePolicyPath)
	if directoryExists(dirBrave) {
		if !checkChromiumPolicy(bravePolicyPath, filters) {
			return false
		}
	}

	return true
}

// Domain normalization and filter generation

// stripWWWPrefix removes a leading www. only if at least two labels remain.
// Otherwise a real name like www.com would become com, blocking the entire .com
// domain through a bare Chromium filter or Firefox's *://*.com/* wildcard.
func stripWWWPrefix(host string) string {
	withoutWWW := strings.TrimPrefix(host, "www.")
	if strings.Contains(withoutWWW, ".") {
		return withoutWWW
	}
	return host
}

// firefoxPatterns converts domains into Firefox WebsiteFilter match patterns.
// Each domain produces two patterns.
//
//	*://*.example.com/*   subdomains such as www, m and app
//	*://example.com/*     the root domain
//
// The scheme wildcard matches HTTP and HTTPS, *. covers subdomains and /* covers
// any path. Chromium, Chrome and Brave discard these wildcards in URLBlocklist.
// Use chromiumFilters for those browsers.
func firefoxPatterns(domains []string) []string {
	set := make(map[string]bool)

	for _, domain := range domains {
		host := NormalizeDomain(domain)
		if host == "" {
			continue
		}

		// Match the exact host, for example *://facebook.com/*.
		set[fmt.Sprintf("*://%s/*", host)] = true

		// For the subdomain wildcard, strip a leading www. to avoid a pattern
		// like *.www.facebook.com.
		base := stripWWWPrefix(host)
		set[fmt.Sprintf("*://*.%s/*", base)] = true
	}

	patterns := make([]string, 0, len(set))
	for p := range set {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)
	return patterns
}

// chromiumFilters converts domains to URLBlocklist filters for Chromium, Chrome
// and Brave. The format is [scheme://][.]host[:port][/path][@query]. A single
// uol.com.br filter covers the root host, subdomains such as www, m and folha,
// and all paths. Chromium silently discards Firefox-style patterns such as
// *://*.host/*. That caused the bug where folha.uol.com.br remained accessible
// despite a block on uol.com.br.
//
// Generate one bare base host per domain. Remove a leading www. because a bare
// host already covers subdomains. A leading dot would restrict matching. See
// https://www.chromium.org/administrators/url-blocklist-filter-format.
func chromiumFilters(domains []string) []string {
	set := make(map[string]bool)

	for _, domain := range domains {
		host := NormalizeDomain(domain)
		if host == "" {
			continue
		}

		// A bare example.com filter covers www.example.com and other subdomains,
		// so collapse www. entries into the same filter.
		host = stripWWWPrefix(host)

		set[host] = true
	}

	filters := make([]string, 0, len(set))
	for f := range set {
		filters = append(filters, f)
	}
	sort.Strings(filters)
	return filters
}

// NormalizeDomain extracts a lowercase host from a domain or URL.
func NormalizeDomain(input string) string {
	s := strings.TrimSpace(strings.ToLower(input))
	if s == "" {
		return ""
	}

	// Extract the host from a full URL.
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err == nil && u != nil && u.Host != "" {
			s = u.Host
		}
	}

	// Strip any path, for example in "example.com/foo".
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}

	// Strip a port such as the one in "example.com:443".
	if i := strings.LastIndexByte(s, ':'); i >= 0 && !strings.Contains(s, "]") {
		s = s[:i]
	}

	s = strings.TrimSpace(strings.TrimSuffix(s, "."))
	if s == "" {
		return ""
	}

	return s
}

// Firefox policy management

// applyFirefoxPolicy creates or updates Firefox's nested policies.json.
//
//	{
//	  "policies": {
//	    "WebsiteFilter": {
//	      "Block": ["*://*.facebook.com/*", "*://facebook.com/*"]
//	    }
//	  }
//	}
//
// Read the existing JSON when available, replace Block with the deduplicated
// patterns and preserve other policies. Otherwise start with a new document.
func applyFirefoxPolicy(patterns []string) error {
	// Step 1. MkdirAll creates any missing parent directories and leaves
	// existing ones in place. Mode 0755 lets all users read and traverse them.
	dir := filepath.Dir(firefoxPolicyPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create directory %s: %w", dir, err)
	}

	// Step 2. Read an existing file so we can preserve unrelated policies.
	rootPolicy := make(map[string]interface{})

	existingContent, err := os.ReadFile(firefoxPolicyPath)
	if err == nil && len(existingContent) > 0 {
		// Unmarshal decodes the existing JSON into a map of keys and values.
		if err := json.Unmarshal(existingContent, &rootPolicy); err != nil {
			// Malformed JSON cannot be merged. Start over with an empty map so
			// we can still write the blocking policy.
			rootPolicy = make(map[string]interface{})
		}
	}

	// Step 3. Look up the policies object. Create it if missing.
	policies, ok := rootPolicy["policies"].(map[string]interface{})
	if !ok {
		// The value is missing or has the wrong type. Create a new map.
		policies = make(map[string]interface{})
	}

	// Step 4. Look up WebsiteFilter inside policies.
	websiteFilter, ok := policies["WebsiteFilter"].(map[string]interface{})
	if !ok {
		websiteFilter = make(map[string]interface{})
	}

	// Step 5. Replace Block with the exact current list. Merging would keep
	// removed domains blocked after users delete them.
	finalBlocks := make([]string, 0, len(patterns))
	for _, p := range patterns {
		finalBlocks = append(finalBlocks, p)
	}

	// Step 6. Reassemble the JSON document and save it.
	websiteFilter["Block"] = finalBlocks
	policies["WebsiteFilter"] = websiteFilter
	rootPolicy["policies"] = policies

	return writeJSON(firefoxPolicyPath, rootPolicy)
}

// removeFirefoxPolicy removes WebsiteFilter. If it is the only policy, delete
// policies.json. Otherwise save the remaining policies so unrelated settings
// configured by a system administrator survive.
func removeFirefoxPolicy() error {
	// Step 1. Read the existing file. There is nothing to remove if it is
	// missing.
	content, err := os.ReadFile(firefoxPolicyPath)
	if err != nil {
		// Ignore a missing file and report other errors, such as permission
		// failures.
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("could not read %s: %w", firefoxPolicyPath, err)
	}

	// Step 2. Decode the existing JSON.
	var rootPolicy map[string]interface{}
	if err := json.Unmarshal(content, &rootPolicy); err != nil {
		// Delete malformed JSON because its policies cannot be decoded.
		return os.Remove(firefoxPolicyPath)
	}

	// Step 3. Check for the policies object.
	policies, ok := rootPolicy["policies"].(map[string]interface{})
	if !ok {
		// Without policies there are no managed rules to remove.
		return nil
	}

	// Step 4. Remove WebsiteFilter.
	delete(policies, "WebsiteFilter")

	// Step 5. Decide whether to delete the file or write the remaining policies
	// back.
	if len(policies) == 0 {
		// No policies remain. Delete the file.
		if err := os.Remove(firefoxPolicyPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("could not remove %s: %w", firefoxPolicyPath, err)
		}
		return nil
	}

	// Save other policies without WebsiteFilter.
	rootPolicy["policies"] = policies
	return writeJSON(firefoxPolicyPath, rootPolicy)
}

// checkFirefoxPolicy checks WebsiteFilter.Block against the exact expected set.
// ApplyBrowserPolicies replaces the entire array, so both missing and unexpected
// patterns should trigger a refresh by the daemon.
func checkFirefoxPolicy(expectedPatterns []string) bool {
	// Read and decode the policy file.
	content, err := os.ReadFile(firefoxPolicyPath)
	if err != nil {
		return false
	}

	var rootPolicy map[string]interface{}
	if err := json.Unmarshal(content, &rootPolicy); err != nil {
		return false
	}

	// Follow policies → WebsiteFilter → Block.
	policies, ok := rootPolicy["policies"].(map[string]interface{})
	if !ok {
		return false
	}

	websiteFilter, ok := policies["WebsiteFilter"].(map[string]interface{})
	if !ok {
		return false
	}

	currentBlocks := extractStrings(websiteFilter["Block"])

	return sameSet(currentBlocks, expectedPatterns)
}

// Chromium, Chrome and Brave policy management

// applyChromiumPolicy creates a policy file for Chromium, Chrome or Brave. The
// filePath parameter selects the browser directory. All three accept the same
// URLBlocklist format, with one bare filter per domain covering the root,
// subdomains and paths (see chromiumFilters).
//
//	{ "URLBlocklist": ["facebook.com"] }
//
// Because open-turkey.json is a dedicated file, we can replace it without
// merging other policies.
func applyChromiumPolicy(filePath string, patterns []string) error {
	// Step 1. Create missing policy directories even if the browser is absent.
	// The policy will already be in place if the user installs it later.
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create directory %s: %w", dir, err)
	}

	// Step 2. Build the policy object. Chromium automatically reads URLBlocklist
	// from JSON files in its managed directory.
	policy := map[string]interface{}{
		"URLBlocklist": patterns,
	}

	return writeJSON(filePath, policy)
}

// checkChromiumPolicy checks that URLBlocklist in the browser's policy file
// matches the expected set of filters exactly.
func checkChromiumPolicy(filePath string, expectedPatterns []string) bool {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return false
	}

	var policy map[string]interface{}
	if err := json.Unmarshal(content, &policy); err != nil {
		return false
	}

	currentBlocks := extractStrings(policy["URLBlocklist"])

	return sameSet(currentBlocks, expectedPatterns)
}

// Shared policy helpers

// removePolicyFile deletes a dedicated Chromium, Chrome or Brave policy file.
// Repeated removal is safe because a missing file counts as success.
func removePolicyFile(filePath string) error {
	err := os.Remove(filePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("could not remove %s: %w", filePath, err)
	}
	return nil
}

// writeJSON serializes a Go map as formatted JSON and writes it to disk.
// Two-space indentation is a common configuration convention that helps system
// administrators inspect and debug the file.
//
// Mode 0644 gives root read and write access (4+2), and the group and everyone
// else read access (4). Browsers run as ordinary users and need to read these
// policies. Only the owner should modify them.
func writeJSON(filePath string, data interface{}) error {
	// MarshalIndent uses an empty prefix for each line and two spaces per
	// indentation level.
	jsonBytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode JSON: %w", err)
	}

	// Follow the Unix text file convention of ending the file with a newline.
	jsonBytes = append(jsonBytes, '\n')

	if err := os.WriteFile(filePath, jsonBytes, 0644); err != nil {
		return fmt.Errorf("could not write %s: %w", filePath, err)
	}

	return nil
}

// extractStrings converts a decoded JSON array into a Go string slice. When
// Unmarshal decodes JSON into map[string]interface{}, each array is a
// []interface{} whose elements need individual type assertions. For example,
// ["a", "b"] becomes []interface{}{"a", "b"} and then []string{"a", "b"}. Ignore
// non-array values and skip elements that are not strings.
func extractStrings(value interface{}) []string {
	// Check for the []interface{} representation used by Unmarshal for generic
	// JSON arrays.
	array, ok := value.([]interface{})
	if !ok {
		return nil
	}

	var result []string
	for _, item := range array {
		// Keep string items and skip other values, such as numbers.
		if str, ok := item.(string); ok {
			result = append(result, str)
		}
	}

	return result
}

// sameSet compares string membership regardless of order or duplicates in the
// current list. The generators already deduplicate and sort the expected values.
// Compare the current set size to the expected length and check every expected
// member.
func sameSet(current, expected []string) bool {
	currentSet := make(map[string]bool, len(current))
	for _, e := range current {
		currentSet[e] = true
	}

	if len(currentSet) != len(expected) {
		return false
	}

	for _, e := range expected {
		if !currentSet[e] {
			return false
		}
	}

	return true
}

// directoryExists checks for a directory on disk. Using a policy directory as a
// proxy for an installed browser is approximate. The directory may exist without
// the browser, or the browser may lack the directory.
//
// After the first activation, applyChromiumPolicy deliberately creates the
// Chromium, Chrome and Brave directories with MkdirAll even for absent browsers.
// That prepares policies for later installations. A successful write also
// creates the expected file, so a missing or mismatched file in an existing
// directory still signals that the daemon needs to refresh it.
func directoryExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}
