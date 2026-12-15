package cli

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/db"
)

// blockRules reads a block's sites and apps from the database at path.
func blockRules(t *testing.T, path, name string) (sites, apps []string) {
	t.Helper()
	database, err := db.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	detail, err := database.GetBlock(name)
	if err != nil {
		t.Fatal(err)
	}
	return detail.Sites, detail.Apps
}

// TestAddSkipsRepeatedRules adds sites and apps that are already in the block,
// repeated in one command or spelled differently before normalization, such
// as process names in other cases. The block keeps each value once.
func TestAddSkipsRepeatedRules(t *testing.T) {
	path := useTestDB(t)
	for _, args := range [][]string{
		{"block", "add-site", "inactive", "example.com", "new.com", "new.com", "https://NEW.com/path"},
		{"block", "add-site", "inactive", "new.com"},
		{"block", "add-app", "inactive", "discord", "Discord"},
		{"block", "add-app", "inactive", "DISCORD", " Steam "},
	} {
		if _, err := runCommand(t, "", args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	sites, apps := blockRules(t, path, "inactive")
	if want := []string{"example.com", "new.com"}; !reflect.DeepEqual(sites, want) {
		t.Errorf("sites = %v, want %v", sites, want)
	}
	if want := []string{"discord", "steam"}; !reflect.DeepEqual(apps, want) {
		t.Errorf("apps = %v, want %v", apps, want)
	}

	// Repeating a value to remove removes it once instead of failing.
	if _, err := runCommand(t, "", "block", "remove-site", "inactive", "new.com", "https://new.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCommand(t, "", "block", "remove-app", "inactive", "steam", "STEAM"); err != nil {
		t.Fatal(err)
	}
	sites, apps = blockRules(t, path, "inactive")
	if !reflect.DeepEqual(sites, []string{"example.com"}) || !reflect.DeepEqual(apps, []string{"discord"}) {
		t.Errorf("after removal: sites %v, apps %v", sites, apps)
	}
}

// TestEditsRejectEmptyValues passes a value that is empty after normalization
// next to a valid one. The command fails, names the rejected argument and
// saves nothing.
func TestEditsRejectEmptyValues(t *testing.T) {
	for _, tc := range []struct{ command, value string }{
		{"add-site", "https://"},
		{"add-site", "/"},
		{"add-site", "  "},
		{"remove-site", "https://"},
		{"remove-site", ""},
		{"add-app", ""},
		{"add-app", "  "},
		{"remove-app", "\t"},
	} {
		t.Run(tc.command+" "+tc.value, func(t *testing.T) {
			path := useTestDB(t)
			valid := "example.org"
			if strings.HasSuffix(tc.command, "-app") {
				valid = "discord"
			}
			if strings.HasPrefix(tc.command, "remove") {
				if _, err := runCommand(t, "", "block", strings.Replace(tc.command, "remove", "add", 1), "inactive", valid); err != nil {
					t.Fatal(err)
				}
			}
			sites, apps := blockRules(t, path, "inactive")

			_, err := runCommand(t, "", "block", tc.command, "inactive", valid, tc.value)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.value)) {
				t.Fatalf("returned %v, want an error naming %q", err, tc.value)
			}
			afterSites, afterApps := blockRules(t, path, "inactive")
			if !reflect.DeepEqual(afterSites, sites) || !reflect.DeepEqual(afterApps, apps) {
				t.Errorf("block changed from %v %v to %v %v", sites, apps, afterSites, afterApps)
			}
		})
	}
}
