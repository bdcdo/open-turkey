package rules

import (
	"strings"
	"testing"
	"unicode"
)

// domainCases maps inputs to the host that NormalizeDomain extracts. All
// supported browsers, the hosts file and the firewall use this host.
var domainCases = []struct {
	name  string
	input string
	want  string
}{
	{"plain domain", "facebook.com", "facebook.com"},
	{"convert uppercase to lowercase", "Facebook.COM", "facebook.com"},
	{"trim surrounding whitespace", "  facebook.com  ", "facebook.com"},
	{"extract host from full URL", "https://www.facebook.com/feed", "www.facebook.com"},
	{"discard path without a scheme", "example.com/foo/bar", "example.com"},
	{"strip port", "example.com:443", "example.com"},
	{"extract host without port from URL", "https://example.com:8080/x", "example.com"},
	{"strip trailing dot", "example.com.", "example.com"},
	{"strip every trailing dot", "example.com..", "example.com"},
	{"strip a space before a trailing dot", "example.com .", "example.com"},
	{"IPv6 address without brackets", "2001:db8::1", ""},
	{"empty string", "", ""},
	{"whitespace only", "   ", ""},
	{"URL without host", "https://", ""},
	{"URL with only a path", "https:///feed", ""},
	{"path only", "/", ""},
	{"dots only", "..", ""},
	{"URL that does not parse", "https://exa mple.com", ""},
	{"URL with an invalid port", "https://example.com:abc", ""},
	{"URL in the query of a domain", "youtube.com/redirect?q=https://x.com", "youtube.com"},
	{"URL in the query after a port", "example.com:443/?next=https://x.com", "example.com"},
	{"bracketed IPv6 address in a URL", "http://[::1]:80/", ""},
	{"bracketed IPv6 address", "[2001:db8::1]", ""},
	{"bracket in a host", "a]b.com", ""},
	{"escaped capital in the host of a URL", "https://%C3%89.com/", "é.com"},
	{"decomposed accent", "cafe\u0301.com", "cafe\u0301.com"},
	{"escape of an invalid byte in the host of a URL", "a://%80", ""},
	{"escaped space before the host of a URL", "https://%C2%A0a.com", "a.com"},
	{"newline that would add a line to /etc/hosts", "a.com\n6.6.6.6 bank.com", ""},
	{"escaped newline in the host of a URL", "https://a.com%0A6.6.6.6", ""},
	{"space inside", "exa mple.com", ""},
	{"tab inside", "a.com\tb.com", ""},
	{"control character", "a\x00.com", ""},
	{"format character", "a\u200b.com", ""},
	{"strip query without a slash", "example.com?ref=x", "example.com"},
	{"strip fragment without a slash", "example.com#x", "example.com"},
	{"strip port before a query", "example.com:443?ref=x", "example.com"},
	{"strip leading dot", ".example.com", "example.com"},
	{"strip every leading dot", "..example.com", "example.com"},
	{"empty label", "a..com", ""},
	{"strip a leading wildcard", "*.example.com", "example.com"},
	{"strip a wildcard in a URL", "https://*.example.com/", "example.com"},
	{"strip repeated wildcards", "*.*.example.com", "example.com"},
	{"wildcard only", "*.", ""},
	{"wildcard inside a label", "*a.com", ""},
	{"underscore in a label", "my_site.example.com", "my_site.example.com"},
	{"hyphen inside a label", "my-site.com", "my-site.com"},
	{"hyphen at the start of a label", "-a.com", ""},
	{"hyphen at the end of a label", "a-.com", ""},
	{"IPv4 address", "192.0.2.1", "192.0.2.1"},
	{"user info without a scheme", "user@example.com", ""},
	{"symbol", "a$b.com", ""},
	{"label of 63 bytes", strings.Repeat("a", 63) + ".com", strings.Repeat("a", 63) + ".com"},
	{"label of 64 bytes", strings.Repeat("a", 64) + ".com", ""},
	{"name of 253 bytes", longName(253), longName(253)},
	{"name of 254 bytes", longName(254), ""},
	// DNS limits the ASCII form ("xn--...") of a Unicode label, not its UTF-8
	// bytes, so only ASCII names have their length checked.
	{"Unicode label of 66 bytes", strings.Repeat("日", 22) + ".jp", strings.Repeat("日", 22) + ".jp"},
}

// longName returns a host name of n bytes made of labels of at most 63.
func longName(n int) string {
	var labels []string
	for n > 0 {
		size := min(n, 63)
		if n-size == 1 {
			// A label of one byte after the dot would leave no room for itself.
			size--
		}
		labels = append(labels, strings.Repeat("a", size))
		n -= size + 1
	}
	return strings.Join(labels, ".")
}

func TestNormalizeDomain(t *testing.T) {
	for _, c := range domainCases {
		t.Run(c.name, func(t *testing.T) {
			if got := NormalizeDomain(c.input); got != c.want {
				t.Errorf("NormalizeDomain(%q) = %q, want %q", c.input, got, c.want)
			}
		})
	}
}

// hostNameRunesOnly reports whether every rune of s is one that a host name
// may hold: a letter, a digit, a mark, "-", "_" or ".". It checks the
// characters apart from isHostName, so the fuzz test does not trust the
// function it tests, and leaves label lengths and hyphens to domainCases.
// None of these runes can end a line or start a comment in /etc/hosts.
func hostNameRunesOnly(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !strings.ContainsRune("-_.", r)
	})
}

// FuzzNormalizeIsIdempotent checks that normalizing a normalized value changes
// nothing and that NormalizeDomain returns "" or a host name. The database
// saves normalized values and the enforcement layers normalize them again, so
// a value must block the same thing in both forms. The hosts file writes the
// host after "0.0.0.0 ", so it must be a single word.
// go test runs the seeds; go test -fuzz explores further.
func FuzzNormalizeIsIdempotent(f *testing.F) {
	for _, c := range domainCases {
		f.Add(c.input)
	}
	for _, name := range []string{" Discord\t", "Éditeur", "STEAM"} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, input string) {
		once := NormalizeDomain(input)
		if NormalizeDomain(once) != once {
			t.Errorf("NormalizeDomain(%q) = %q, which normalizes to %q", input, once, NormalizeDomain(once))
		}
		if !hostNameRunesOnly(once) {
			t.Errorf("NormalizeDomain(%q) = %q, which is not a host name", input, once)
		}
		if once := NormalizeProcessName(input); NormalizeProcessName(once) != once {
			t.Errorf("NormalizeProcessName(%q) = %q, which normalizes to %q", input, once, NormalizeProcessName(once))
		}
	})
}
