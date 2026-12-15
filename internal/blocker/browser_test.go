package blocker

import (
	"reflect"
	"testing"
)

// TestFirefoxPatterns checks WebsiteFilter match patterns (*://.../*). Each
// domain produces an exact pattern and a subdomain wildcard. The test covers
// stripping www. from the wildcard base, deduplication and sorting.
func TestFirefoxPatterns(t *testing.T) {
	cases := []struct {
		name    string
		domains []string
		want    []string
	}{
		{
			name:    "root domain generates both patterns",
			domains: []string{"facebook.com"},
			want:    []string{"*://*.facebook.com/*", "*://facebook.com/*"},
		},
		{
			name:    "drop www from wildcard",
			domains: []string{"www.facebook.com"},
			want:    []string{"*://*.facebook.com/*", "*://www.facebook.com/*"},
		},
		{
			name:    "root and www share one wildcard",
			domains: []string{"facebook.com", "www.facebook.com"},
			want:    []string{"*://*.facebook.com/*", "*://facebook.com/*", "*://www.facebook.com/*"},
		},
		{
			name:    "repeated domain yields unique patterns",
			domains: []string{"facebook.com", "facebook.com"},
			want:    []string{"*://*.facebook.com/*", "*://facebook.com/*"},
		},
		{
			name:    "www before a single label does not create a TLD wildcard",
			domains: []string{"www.com"},
			want:    []string{"*://*.www.com/*", "*://www.com/*"},
		},
		{
			name:    "ignore empty entries",
			domains: []string{"", "   "},
			want:    []string{},
		},
		{
			name:    "no domains yields an empty list",
			domains: nil,
			want:    []string{},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := firefoxPatterns(c.domains)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("firefoxPatterns(%v) = %v, want %v", c.domains, got, c.want)
			}
		})
	}
}

// TestChromiumFilters checks URLBlocklist for Chromium, Chrome and Brave. Each
// domain produces a single bare filter after removing www., deduplicating and
// sorting. The uol.com.br regression case covers Folha (folha.uol.com.br), which
// used to slip through. A bare filter matches subdomains without an explicit
// wildcard.
func TestChromiumFilters(t *testing.T) {
	cases := []struct {
		name    string
		domains []string
		want    []string
	}{
		{
			name:    "root domain yields a bare filter",
			domains: []string{"facebook.com"},
			want:    []string{"facebook.com"},
		},
		{
			name:    "remove www because bare filters cover subdomains",
			domains: []string{"www.facebook.com"},
			want:    []string{"facebook.com"},
		},
		{
			name:    "root and www share a bare filter",
			domains: []string{"facebook.com", "www.facebook.com"},
			want:    []string{"facebook.com"},
		},
		{
			name:    "Folha regression - uol.com.br covers its subdomains",
			domains: []string{"uol.com.br"},
			want:    []string{"uol.com.br"},
		},
		{
			name:    "normalize full URL to bare host",
			domains: []string{"https://www.uol.com.br/folha"},
			want:    []string{"uol.com.br"},
		},
		{
			name:    "www before a single label does not block the entire TLD",
			domains: []string{"www.com"},
			want:    []string{"www.com"},
		},
		{
			name:    "sort multiple domains",
			domains: []string{"reddit.com", "globo.com"},
			want:    []string{"globo.com", "reddit.com"},
		},
		{
			name:    "ignore empty entries",
			domains: []string{"", "   "},
			want:    []string{},
		},
		{
			name:    "no domains yields an empty list",
			domains: nil,
			want:    []string{},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := chromiumFilters(c.domains)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("chromiumFilters(%v) = %v, want %v", c.domains, got, c.want)
			}
		})
	}
}
