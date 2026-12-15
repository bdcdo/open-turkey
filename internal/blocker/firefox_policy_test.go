package blocker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// These tests point the Firefox policy and ownership paths at a temporary
// directory. They never touch the real system policies.

// useTempFirefoxPaths redirects the Firefox paths for one test and returns the
// policy path.
func useTempFirefoxPaths(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldPolicy, oldState := firefoxPolicyPath, firefoxStatePath
	firefoxPolicyPath = filepath.Join(dir, "etc", "firefox", "policies", "policies.json")
	firefoxStatePath = filepath.Join(dir, "var", "firefox-policy-state.json")
	t.Cleanup(func() { firefoxPolicyPath, firefoxStatePath = oldPolicy, oldState })
	return firefoxPolicyPath
}

// writePolicy writes raw content to the policy file, creating its directory.
func writePolicy(t *testing.T, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(firefoxPolicyPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(firefoxPolicyPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// readPolicy decodes the policy file for comparison.
func readPolicy(t *testing.T) map[string]interface{} {
	t.Helper()
	content, err := os.ReadFile(firefoxPolicyPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]interface{}
	if err := json.Unmarshal(content, &root); err != nil {
		t.Fatalf("invalid JSON written: %v\n%s", err, content)
	}
	return root
}

// decode parses a JSON literal used as an expected value.
func decode(t *testing.T, content string) map[string]interface{} {
	t.Helper()
	var root map[string]interface{}
	if err := json.Unmarshal([]byte(content), &root); err != nil {
		t.Fatal(err)
	}
	return root
}

// blockList returns WebsiteFilter.Block as sorted strings.
func blockList(t *testing.T) []string {
	t.Helper()
	policies, _ := readPolicy(t)["policies"].(map[string]interface{})
	filter, _ := policies["WebsiteFilter"].(map[string]interface{})
	list := extractStrings(filter["Block"])
	sort.Strings(list)
	return list
}

func assertPolicy(t *testing.T, want string) {
	t.Helper()
	if got := readPolicy(t); !reflect.DeepEqual(got, decode(t, want)) {
		gotJSON, _ := json.Marshal(got)
		t.Errorf("policies.json = %s\nwant %s", gotJSON, want)
	}
}

func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s should not exist (err = %v)", path, err)
	}
}

var (
	facebook = firefoxPatterns([]string{"facebook.com"})
	reddit   = firefoxPatterns([]string{"reddit.com"})
	both     = firefoxPatterns([]string{"facebook.com", "reddit.com"})
)

// thirdParty is a policy file another administrator or tool maintains.
const thirdParty = `{
  "policies": {
    "DisableTelemetry": true,
    "Preferences": {"browser.cache.disk.capacity": 9007199254740993},
    "WebsiteFilter": {
      "Block": ["*://*.casino.example/*", 42],
      "Exceptions": ["*://*.facebook.com/groups/*"]
    }
  },
  "comment": "<managed by ops & co>"
}`

func TestFirefoxFreshApplyAndRemoveLeaveNoTrace(t *testing.T) {
	path := useTempFirefoxPaths(t)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, `{"policies":{"WebsiteFilter":{"Block":["*://*.facebook.com/*","*://facebook.com/*"]}}}`)
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should pass after apply")
	}

	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertNoFile(t, path)
	assertNoFile(t, firefoxStatePath)
}

func TestFirefoxPreservesThirdPartyPolicies(t *testing.T) {
	useTempFirefoxPaths(t)
	writePolicy(t, thirdParty)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should accept entries from other sources")
	}
	want := []string{"*://*.casino.example/*", "*://*.facebook.com/*", "*://facebook.com/*"}
	if got := blockList(t); !reflect.DeepEqual(got, want) {
		t.Errorf("Block = %v, want %v", got, want)
	}
	content, _ := os.ReadFile(firefoxPolicyPath)
	if !strings.Contains(string(content), "9007199254740993") || !strings.Contains(string(content), "<managed by ops & co>") {
		t.Errorf("other values changed:\n%s", content)
	}

	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, thirdParty)
	assertNoFile(t, firefoxStatePath)
}

func TestFirefoxKeepsCoincidingThirdPartyEntry(t *testing.T) {
	useTempFirefoxPaths(t)
	original := `{"policies":{"WebsiteFilter":{"Block":["*://facebook.com/*"]}}}`
	writePolicy(t, original)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	// The existing entry is not duplicated.
	if got := blockList(t); !reflect.DeepEqual(got, facebook) {
		t.Errorf("Block = %v, want %v", got, facebook)
	}

	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, original)
}

func TestFirefoxRemovesOnlyOneCopyOfDuplicatedEntry(t *testing.T) {
	useTempFirefoxPaths(t)
	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}

	// Someone else adds their own copy of an Open Turkey entry and an
	// exception after the block started.
	root := readPolicy(t)
	filter := root["policies"].(map[string]interface{})["WebsiteFilter"].(map[string]interface{})
	filter["Block"] = append(filter["Block"].([]interface{}), "*://facebook.com/*")
	filter["Exceptions"] = []interface{}{"*://facebook.com/help/*"}
	if err := writeJSON(firefoxPolicyPath, root); err != nil {
		t.Fatal(err)
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should accept external additions")
	}

	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	// Open Turkey created WebsiteFilter, but it still holds other entries.
	assertPolicy(t, `{"policies":{"WebsiteFilter":{"Block":["*://facebook.com/*"],"Exceptions":["*://facebook.com/help/*"]}}}`)
}

func TestFirefoxIdempotentApply(t *testing.T) {
	useTempFirefoxPaths(t)
	writePolicy(t, thirdParty)
	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(firefoxPolicyPath)
	firstState, _ := os.ReadFile(firefoxStatePath)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(firefoxPolicyPath)
	secondState, _ := os.ReadFile(firefoxStatePath)
	if string(first) != string(second) || string(firstState) != string(secondState) {
		t.Errorf("second apply changed the files:\n%s\n%s", first, second)
	}
}

func TestFirefoxPartialAndLastBlockRemoval(t *testing.T) {
	useTempFirefoxPaths(t)
	writePolicy(t, thirdParty)

	if err := applyFirefoxPolicy(both); err != nil {
		t.Fatal(err)
	}

	// Stopping the block with reddit.com leaves facebook.com active. A new
	// call reads the record from disk, as after a daemon restart.
	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	want := []string{"*://*.casino.example/*", "*://*.facebook.com/*", "*://facebook.com/*"}
	if got := blockList(t); !reflect.DeepEqual(got, want) {
		t.Errorf("Block = %v, want %v", got, want)
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should pass for the remaining block")
	}
	if checkFirefoxPolicy(both) {
		t.Error("check should fail for the removed block")
	}

	// Stopping the last block restores the original file.
	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, thirdParty)
}

func TestFirefoxCheckDetectsStaleRecord(t *testing.T) {
	useTempFirefoxPaths(t)
	if err := applyFirefoxPolicy(both); err != nil {
		t.Fatal(err)
	}
	if checkFirefoxPolicy(facebook) {
		t.Error("check should fail while reddit.com entries are still recorded")
	}
}

func TestFirefoxRestoresEntryRemovedByHand(t *testing.T) {
	useTempFirefoxPaths(t)
	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, `{"policies":{"WebsiteFilter":{"Block":["*://facebook.com/*"]},"DisableTelemetry":true}}`)
	if checkFirefoxPolicy(facebook) {
		t.Error("check should fail when an entry is missing")
	}

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("apply should restore the missing entry")
	}

	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	// The file Open Turkey created still holds another policy.
	assertPolicy(t, `{"policies":{"DisableTelemetry":true}}`)
}

func TestFirefoxIdleRemoveLeavesUnrecordedRules(t *testing.T) {
	path := useTempFirefoxPaths(t)

	// Legacy versions wrote exactly these patterns without a record. Without
	// proof of authorship, the daemon's idle pass must not remove them.
	for _, content := range []string{
		`{"policies":{"WebsiteFilter":{"Block":["*://*.facebook.com/*","*://facebook.com/*"]}}}`,
		`{not json`,
	} {
		writePolicy(t, content)
		if err := removeFirefoxPolicy(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != content {
			t.Errorf("remove changed %s:\n%s", content, got)
		}
	}
}

func TestFirefoxLegacyEntriesAreNotAdopted(t *testing.T) {
	useTempFirefoxPaths(t)
	legacy := `{"policies":{"WebsiteFilter":{"Block":["*://*.facebook.com/*","*://facebook.com/*"]}}}`
	writePolicy(t, legacy)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should pass")
	}
	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, legacy)
}

func TestFirefoxRejectsInvalidOrUnreadableFiles(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"invalid JSON", `{"policies": {`},
		{"trailing data", `{"policies": {}} trailing`},
		{"top level is not an object", `["*://x/*"]`},
		{"policies is not an object", `{"policies": []}`},
		{"WebsiteFilter is not an object", `{"policies": {"WebsiteFilter": "x"}}`},
		{"Block is not a list", `{"policies": {"WebsiteFilter": {"Block": "x"}}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := useTempFirefoxPaths(t)
			writePolicy(t, c.content)

			if err := applyFirefoxPolicy(facebook); err == nil {
				t.Error("apply should fail")
			}
			if checkFirefoxPolicy(facebook) {
				t.Error("check should fail")
			}
			if got, _ := os.ReadFile(path); string(got) != c.content {
				t.Errorf("apply changed the file:\n%s", got)
			}
			assertNoFile(t, firefoxStatePath)
		})
	}

	t.Run("remove with a record", func(t *testing.T) {
		path := useTempFirefoxPaths(t)
		if err := applyFirefoxPolicy(facebook); err != nil {
			t.Fatal(err)
		}
		writePolicy(t, `{"policies": {`)
		if err := removeFirefoxPolicy(); err == nil {
			t.Error("remove should fail")
		}
		if got, _ := os.ReadFile(path); string(got) != `{"policies": {` {
			t.Errorf("remove changed the file:\n%s", got)
		}
		if _, err := os.Stat(firefoxStatePath); err != nil {
			t.Errorf("the record should survive: %v", err)
		}
	})

	t.Run("unreadable", func(t *testing.T) {
		path := useTempFirefoxPaths(t)
		// A directory in place of the file fails to read even as root.
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
		if err := applyFirefoxPolicy(facebook); err == nil {
			t.Error("apply should fail")
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Errorf("the path should be untouched: %v", err)
		}
	})
}

func TestFirefoxKeepsFileModeAndSymlink(t *testing.T) {
	path := useTempFirefoxPaths(t)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(filepath.Dir(path), "managed.json")
	if err := os.WriteFile(target, []byte(`{"policies":{"DisableTelemetry":true}}`), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symbolic link should remain: %v", err)
	}
	if info, err := os.Stat(target); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0640 {
		t.Errorf("the target mode = %v, want 0640", info.Mode().Perm())
	}
	if !checkFirefoxPolicy(facebook) {
		t.Error("check should read through the link")
	}
}

func TestFirefoxPrunesOnlyEmptyContainersItCreated(t *testing.T) {
	useTempFirefoxPaths(t)
	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}

	// An administrator adds an exception to the WebsiteFilter Open Turkey
	// created. Stopping keeps it and the record of the file.
	writePolicy(t, `{"policies":{"WebsiteFilter":{"Block":["*://*.facebook.com/*","*://facebook.com/*"],"Exceptions":["*://facebook.com/help/*"]}}}`)
	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, `{"policies":{"WebsiteFilter":{"Exceptions":["*://facebook.com/help/*"]}}}`)

	// Once the exception is gone, the empty containers Open Turkey created
	// are removed, along with the file and the record.
	writePolicy(t, `{"policies":{"WebsiteFilter":{}}}`)
	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertNoFile(t, firefoxPolicyPath)
	assertNoFile(t, firefoxStatePath)
}

func TestFirefoxKeepsEmptyContainersFromOthers(t *testing.T) {
	useTempFirefoxPaths(t)
	original := `{"policies":{"WebsiteFilter":{"Block":[]}}}`
	writePolicy(t, original)

	if err := applyFirefoxPolicy(facebook); err != nil {
		t.Fatal(err)
	}
	if err := removeFirefoxPolicy(); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, original)
	assertNoFile(t, firefoxStatePath)
}

func TestWriteJSONSkipsIdenticalContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "open-turkey.json")
	if err := writeJSON(path, map[string]interface{}{"URLBlocklist": []string{"facebook.com"}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(path, map[string]interface{}{"URLBlocklist": []string{"facebook.com"}}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("identical content should not replace the file")
	}
}
