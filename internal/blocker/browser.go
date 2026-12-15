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
// Firefox shares /etc/firefox/policies/policies.json across policies. Open
// Turkey adds its patterns to the nested Block list, records them in
// /var/lib/open-turkey/firefox-policy-state.json and later removes only those.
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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// Chromium-based browser policy paths. Each browser has a managed directory
// where we can keep a separate file. The shared Firefox file is declared with
// the Firefox policy code below.
const (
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
//
// Each browser is handled independently, so an invalid Firefox file does not
// stop the Chromium-based policies. The errors are joined.
func ApplyBrowserPolicies(domains []string) error {
	// Step 1. Generate a separate set of patterns for each format.
	patterns := firefoxPatterns(domains)
	filters := chromiumFilters(domains)

	var errs []error

	// Step 2. Use Firefox's nested WebsiteFilter policy.
	if err := applyFirefoxPolicy(patterns); err != nil {
		errs = append(errs, fmt.Errorf("could not apply the Firefox policy: %w", err))
	}

	// Step 3. Write a dedicated Chromium file with URLBlocklist.
	if err := applyChromiumPolicy(chromiumPolicyPath, filters); err != nil {
		errs = append(errs, fmt.Errorf("could not apply the Chromium policy: %w", err))
	}

	// Step 4. Chrome uses the Chromium format in its own directory.
	if err := applyChromiumPolicy(chromePolicyPath, filters); err != nil {
		errs = append(errs, fmt.Errorf("could not apply the Google Chrome policy: %w", err))
	}

	// Step 5. Brave also uses Chromium's format in a separate directory.
	if err := applyChromiumPolicy(bravePolicyPath, filters); err != nil {
		errs = append(errs, fmt.Errorf("could not apply the Brave policy: %w", err))
	}

	return errors.Join(errs...)
}

// RemoveBrowserPolicies removes blocking policies from all browsers.
//
// Firefox may share policies.json with unrelated policies. Remove only the
// entries Open Turkey recorded as its own (see syncFirefoxPolicy).
//
// Chromium, Chrome and Brave each use a separate open-turkey.json. Deleting that
// file leaves other managed files untouched. As with ApplyBrowserPolicies, each
// browser is handled independently and the errors are joined.
func RemoveBrowserPolicies() error {
	var errs []error

	// Step 1. Preserve unrelated Firefox policies during removal.
	if err := removeFirefoxPolicy(); err != nil {
		errs = append(errs, fmt.Errorf("could not remove the Firefox policy: %w", err))
	}

	// Step 2. Delete our Chromium file. A missing file already satisfies the
	// request.
	if err := removePolicyFile(chromiumPolicyPath); err != nil {
		errs = append(errs, fmt.Errorf("could not remove the Chromium policy: %w", err))
	}

	// Step 3. Remove the Google Chrome policy.
	if err := removePolicyFile(chromePolicyPath); err != nil {
		errs = append(errs, fmt.Errorf("could not remove the Google Chrome policy: %w", err))
	}

	// Step 4. Remove the Brave policy.
	if err := removePolicyFile(bravePolicyPath); err != nil {
		errs = append(errs, fmt.Errorf("could not remove the Brave policy: %w", err))
	}

	return errors.Join(errs...)
}

// IsBrowserPoliciesApplied checks every browser whose policy directory exists.
// With no domains, the Chromium-based files must hold an empty list and Firefox
// must hold no Open Turkey entry, so app-only blocks do not trigger a rewrite on
// every daemon pass.
// Each Chromium-based file must match the expected set. Firefox's shared Block
// list must contain every expected pattern, with no leftover Open Turkey entry
// for a domain that is no longer blocked. A single missing or changed policy
// returns false so the daemon can repair manual edits.
func IsBrowserPoliciesApplied(domains []string) bool {
	// Generate expected rules in both formats, just as ApplyBrowserPolicies
	// does.
	patterns := firefoxPatterns(domains)
	filters := chromiumFilters(domains)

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

// NormalizeDomain extracts a lowercase host from a domain or URL. It returns ""
// when the input names no host, for example "https://", "/", a URL that does
// not parse or blank input.
func NormalizeDomain(input string) string {
	s := strings.TrimSpace(strings.ToLower(input))
	if s == "" {
		return ""
	}

	// Extract the host from a full URL. A URL without a host, such as
	// "https://", or one that does not parse, such as "https://exa mple.com",
	// names nothing to block. A "://" later in the input, as in
	// "example.com/?next=https://x.com", does not start a URL.
	if startsWithScheme(s) {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return ""
		}
		s = u.Host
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

// startsWithScheme reports whether the lowercase s starts with a URL scheme
// followed by "://", for example "https://". A scheme is a letter followed by
// letters, digits, "+", "-" or ".".
func startsWithScheme(s string) bool {
	end := strings.Index(s, "://")
	if end <= 0 {
		return false
	}
	for i, c := range s[:end] {
		letter := c >= 'a' && c <= 'z'
		other := c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
		if !letter && (i == 0 || !other) {
			return false
		}
	}
	return true
}

// Firefox policy management
//
// Firefox reads one shared policies.json, so system administrators and other
// tools may keep their own policies and WebsiteFilter entries in it. Open Turkey
// edits WebsiteFilter.Block in place and records what it added in
// firefoxStatePath. Only recorded entries count as Open Turkey's own.
//
//   - Applying adds each missing pattern and records it. A pattern already in
//     Block belongs to whoever put it there, so Open Turkey neither duplicates nor
//     records it.
//   - Removing deletes one occurrence of each recorded entry. Copies added by
//     others, Exceptions, other WebsiteFilter fields and other policies stay.
//   - Open Turkey deletes Block, WebsiteFilter, policies or the file only if it
//     created that container and nothing else remains in it.
//   - An invalid or unreadable policies.json is reported and left untouched.
//
// Limits. An entry Open Turkey added is indistinguishable from the same string
// added later by someone else, unless they add a second copy. Entries written
// before Open Turkey kept a record, by older versions, are never removed
// automatically. Rewriting the file normalizes formatting and key order and
// drops duplicate JSON keys. A change made by another program between the read
// and the write can be lost.

// Firefox paths are variables so tests can point them at temporary files.
var (
	// firefoxPolicyPath is the system policy file that Firefox reads
	// automatically on Linux.
	firefoxPolicyPath = "/etc/firefox/policies/policies.json"

	// firefoxStatePath records which Firefox entries Open Turkey added. It lives
	// next to the database so it survives restarts.
	firefoxStatePath = "/var/lib/open-turkey/firefox-policy-state.json"
)

// Levels of the Firefox policy document, from the Block list out to the file.
// Creating a level creates every level inside it.
const (
	levelNone = iota
	levelBlock
	levelWebsiteFilter
	levelPolicies
	levelFile
)

// firefoxState is the ownership record stored in firefoxStatePath.
type firefoxState struct {
	// Owned lists the Block entries Open Turkey added. Each accounts for one
	// occurrence in the file.
	Owned []string `json:"owned"`

	// Created is the outermost level Open Turkey created, or levelNone.
	Created int `json:"created"`
}

// firefoxDoc is a decoded policies.json with direct references to the nested
// objects that hold WebsiteFilter.Block. A nil field means that level is absent.
type firefoxDoc struct {
	root     map[string]interface{}
	policies map[string]interface{}
	filter   map[string]interface{}
}

// block returns WebsiteFilter.Block and whether the key exists.
// readFirefoxPolicy has already checked that it is a list.
func (d *firefoxDoc) block() ([]interface{}, bool) {
	v, ok := d.filter["Block"]
	list, _ := v.([]interface{})
	return list, ok
}

// applyFirefoxPolicy makes Block contain every pattern and removes entries Open
// Turkey added for domains that are no longer blocked.
func applyFirefoxPolicy(patterns []string) error {
	return syncFirefoxPolicy(patterns)
}

// removeFirefoxPolicy removes every entry Open Turkey added and any empty
// container it created. Without a record it leaves the file untouched.
func removeFirefoxPolicy() error {
	return syncFirefoxPolicy(nil)
}

// syncFirefoxPolicy updates policies.json and the ownership record so Block
// contains the given patterns and no other Open Turkey entries.
func syncFirefoxPolicy(patterns []string) error {
	unlock, err := lockFirefoxState()
	if err != nil {
		return err
	}
	defer unlock()

	state, err := readFirefoxState()
	if err != nil {
		return err
	}

	// Without a record and with nothing to add, nothing in the file is ours.
	// The daemon runs this every five seconds when no block is active.
	if len(state.Owned) == 0 && state.Created == levelNone && len(patterns) == 0 {
		return nil
	}

	doc, err := readFirefoxPolicy()
	if err != nil {
		return err
	}
	before, err := encodeJSON(doc.root)
	if err != nil {
		return err
	}

	// Step 1. Drop one occurrence of each recorded entry no longer wanted.
	desired := stringSet(patterns)
	block, _ := doc.block()
	var owned []string
	for _, o := range state.Owned {
		if desired[o] {
			owned = append(owned, o)
		} else {
			block = removeOne(block, o)
		}
	}

	// Step 2. Add missing patterns. A pattern already present stays with
	// whoever added it. A recorded entry removed by hand is added back.
	present := stringSet(extractStrings(block))
	for _, p := range patterns {
		if present[p] {
			continue
		}
		block = append(block, p)
		present[p] = true
		if !slices.Contains(owned, p) {
			owned = append(owned, p)
		}
	}
	sort.Strings(owned)

	// Step 3. Store the list, then drop the empty containers Open Turkey
	// created.
	claimed := max(state.Created, doc.setBlock(block))
	next := firefoxState{Owned: owned, Created: doc.prune(claimed)}

	after, err := encodeJSON(doc.root)
	if err != nil {
		return err
	}
	fileChanged := !bytes.Equal(before, after)
	if !fileChanged && reflect.DeepEqual(state, next) {
		return nil
	}

	// Step 4. Before changing the file, record the union of old and new
	// entries, so a failure can only leave a claim on an entry that is absent
	// from the file. Then write the file and the final record.
	if fileChanged {
		interim := firefoxState{Owned: union(state.Owned, owned), Created: claimed}
		if err := writeFirefoxState(interim); err != nil {
			return err
		}
		if doc.root == nil {
			err = removePolicyFile(firefoxPolicyPath)
		} else {
			err = writeFileAtomic(firefoxPolicyPath, after)
		}
		if err != nil {
			return err
		}
	}
	return writeFirefoxState(next)
}

// checkFirefoxPolicy reports whether Block contains every expected pattern and
// the record holds no entry for a domain that is no longer blocked. Entries from
// other sources do not matter.
func checkFirefoxPolicy(expectedPatterns []string) bool {
	state, err := readFirefoxState()
	if err != nil {
		return false
	}
	doc, err := readFirefoxPolicy()
	if err != nil {
		return false
	}

	expected := stringSet(expectedPatterns)
	for _, o := range state.Owned {
		if !expected[o] {
			return false
		}
	}

	block, _ := doc.block()
	present := stringSet(extractStrings(block))
	for _, p := range expectedPatterns {
		if !present[p] {
			return false
		}
	}
	return true
}

// readFirefoxPolicy decodes policies.json. A missing file yields an empty
// document. Read errors, invalid JSON and unexpected types are errors, so
// callers never overwrite content they could not understand.
func readFirefoxPolicy() (*firefoxDoc, error) {
	content, err := os.ReadFile(firefoxPolicyPath)
	if os.IsNotExist(err) {
		return &firefoxDoc{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", firefoxPolicyPath, err)
	}

	doc := &firefoxDoc{root: map[string]interface{}{}}
	if len(bytes.TrimSpace(content)) == 0 {
		return doc, nil
	}

	// UseNumber keeps numbers in other policies exactly as written.
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	var value interface{}
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON, leaving it untouched: %w", firefoxPolicyPath, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s has data after the JSON object, leaving it untouched", firefoxPolicyPath)
	}

	root, ok := value.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("%s does not contain a JSON object, leaving it untouched", firefoxPolicyPath)
	}
	doc.root = root

	if doc.policies, err = jsonObject(root, "policies"); err != nil {
		return nil, err
	}
	if doc.filter, err = jsonObject(doc.policies, "WebsiteFilter"); err != nil {
		return nil, err
	}
	if v, ok := doc.filter["Block"]; ok {
		if _, ok := v.([]interface{}); !ok {
			return nil, fmt.Errorf("WebsiteFilter.Block in %s is not a list, leaving the file untouched", firefoxPolicyPath)
		}
	}
	return doc, nil
}

// jsonObject returns parent[key] when it is a JSON object and nil when the key
// is absent.
func jsonObject(parent map[string]interface{}, key string) (map[string]interface{}, error) {
	v, ok := parent[key]
	if !ok {
		return nil, nil
	}
	obj, ok := v.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("%q in %s is not a JSON object, leaving the file untouched", key, firefoxPolicyPath)
	}
	return obj, nil
}

// setBlock stores block in the document and returns the outermost level it had
// to create. An empty list never creates anything.
func (d *firefoxDoc) setBlock(block []interface{}) int {
	if block == nil {
		block = []interface{}{}
	}
	if _, ok := d.block(); ok {
		d.filter["Block"] = block
		return levelNone
	}
	if len(block) == 0 {
		return levelNone
	}

	created := levelBlock
	if d.root == nil {
		d.root = map[string]interface{}{}
		created = levelFile
	}
	if d.policies == nil {
		d.policies = map[string]interface{}{}
		d.root["policies"] = d.policies
		created = max(created, levelPolicies)
	}
	if d.filter == nil {
		d.filter = map[string]interface{}{}
		d.policies["WebsiteFilter"] = d.filter
		created = max(created, levelWebsiteFilter)
	}
	d.filter["Block"] = block
	return created
}

// prune deletes the empty containers Open Turkey created, from Block outward.
// A nil root means the file should be deleted. It returns the level Open Turkey
// still owns, which is levelNone once the outermost claimed container is gone.
func (d *firefoxDoc) prune(created int) int {
	if block, ok := d.block(); ok && created >= levelBlock && len(block) == 0 {
		delete(d.filter, "Block")
	}
	if d.filter != nil && created >= levelWebsiteFilter && len(d.filter) == 0 {
		delete(d.policies, "WebsiteFilter")
		d.filter = nil
	}
	if d.policies != nil && created >= levelPolicies && len(d.policies) == 0 {
		delete(d.root, "policies")
		d.policies = nil
	}
	if d.root != nil && created >= levelFile && len(d.root) == 0 {
		d.root = nil
	}

	var exists bool
	switch created {
	case levelBlock:
		_, exists = d.block()
	case levelWebsiteFilter:
		exists = d.filter != nil
	case levelPolicies:
		exists = d.policies != nil
	case levelFile:
		exists = d.root != nil
	}
	if !exists {
		return levelNone
	}
	return created
}

// readFirefoxState loads the ownership record. A missing record is empty.
func readFirefoxState() (firefoxState, error) {
	var state firefoxState
	content, err := os.ReadFile(firefoxStatePath)
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("could not read %s: %w", firefoxStatePath, err)
	}
	if err := json.Unmarshal(content, &state); err != nil {
		return state, fmt.Errorf("%s is not valid JSON: %w", firefoxStatePath, err)
	}
	sort.Strings(state.Owned)
	return state, nil
}

// writeFirefoxState saves the ownership record, or deletes it when it holds
// nothing.
func writeFirefoxState(state firefoxState) error {
	if len(state.Owned) == 0 && state.Created == levelNone {
		return removePolicyFile(firefoxStatePath)
	}
	return writeJSON(firefoxStatePath, state)
}

// lockFirefoxState serializes updates between the CLI and the daemon, which
// both run as root. Closing the file releases the lock.
func lockFirefoxState() (func(), error) {
	dir := filepath.Dir(firefoxStatePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("could not create directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(firefoxStatePath+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("could not open the Firefox policy lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("could not lock the Firefox policy: %w", err)
	}
	return func() { f.Close() }, nil
}

// removeOne returns list without the first occurrence of s, leaving list
// itself unchanged.
func removeOne(list []interface{}, s string) []interface{} {
	if i := slices.Index(list, interface{}(s)); i >= 0 {
		return slices.Concat(list[:i], list[i+1:])
	}
	return list
}

// union returns the sorted distinct strings from both lists.
func union(a, b []string) []string {
	result := slices.Concat(a, b)
	slices.Sort(result)
	return slices.Compact(result)
}

// stringSet returns the members of list as a set.
func stringSet(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, s := range list {
		set[s] = true
	}
	return set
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
//
// writeJSON creates missing policy directories even if the browser is absent,
// so the policy is already in place if the user installs it later.
func applyChromiumPolicy(filePath string, patterns []string) error {
	// Chromium automatically reads URLBlocklist from JSON files in its managed
	// directory.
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

// removePolicyFile deletes a policy or record file. Repeated removal is safe because a missing file counts as success.
func removePolicyFile(filePath string) error {
	err := os.Remove(filePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("could not remove %s: %w", filePath, err)
	}
	return nil
}

// writeJSON writes data as formatted JSON with writeFileAtomic.
func writeJSON(filePath string, data interface{}) error {
	jsonBytes, err := encodeJSON(data)
	if err != nil {
		return err
	}
	return writeFileAtomic(filePath, jsonBytes)
}

// writeFileAtomic replaces filePath through a temporary file and a rename, so a
// browser or a crash never sees a half-written file. Missing parent directories
// are created with mode 0755, which lets all users read and traverse them.
//
// Identical content is not rewritten. A symbolic link is followed and its target
// replaced. An existing file keeps its mode, owner and group, but not ACLs or
// extended attributes. New files get mode 0644, which gives root read and write
// access and everyone else read access. Browsers run as ordinary users and need
// to read these policies. Only the owner should modify them.
func writeFileAtomic(filePath string, data []byte) error {
	if target, err := filepath.EvalSymlinks(filePath); err == nil {
		filePath = target
	}
	if current, err := os.ReadFile(filePath); err == nil && bytes.Equal(current, data) {
		return nil
	}
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create directory %s: %w", dir, err)
	}
	mode := os.FileMode(0644)
	uid, gid := -1, -1
	if info, err := os.Stat(filePath); err == nil {
		mode = info.Mode().Perm()
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(filePath)+".tmp-*")
	if err != nil {
		return fmt.Errorf("could not write %s: %w", filePath, err)
	}
	defer os.Remove(tmp.Name())

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil && uid >= 0 && (uid != os.Getuid() || gid != os.Getgid()) {
		err = tmp.Chown(uid, gid)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filePath)
	}
	if err != nil {
		return fmt.Errorf("could not write %s: %w", filePath, err)
	}
	return nil
}

// encodeJSON formats data with two-space indentation and a trailing newline,
// following the Unix text file convention. HTML characters stay unescaped so
// values from other policies keep their original text.
func encodeJSON(data interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return nil, fmt.Errorf("could not encode JSON: %w", err)
	}
	return buf.Bytes(), nil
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
