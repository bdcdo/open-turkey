package rules

import "testing"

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
	{"bracketed IPv6 address keeps its port", "http://[::1]:80/", "[::1]:80"},
	{"escaped capital in the host of a URL", "https://%C3%89.com/", "é.com"},
	{"escape of an invalid byte in the host of a URL", "a://%80", "\uFFFD"},
	{"escaped space before the host of a URL", "https://%C2%A0a.com", "a.com"},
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

// FuzzNormalizeIsIdempotent checks that normalizing a normalized value changes
// nothing. The database saves normalized values and the enforcement layers
// normalize them again, so a value must block the same thing in both forms.
// go test runs the seeds; go test -fuzz explores further.
func FuzzNormalizeIsIdempotent(f *testing.F) {
	for _, c := range domainCases {
		f.Add(c.input)
	}
	for _, name := range []string{" Discord\t", "Éditeur", "STEAM"} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if once := NormalizeDomain(input); NormalizeDomain(once) != once {
			t.Errorf("NormalizeDomain(%q) = %q, which normalizes to %q", input, once, NormalizeDomain(once))
		}
		if once := NormalizeProcessName(input); NormalizeProcessName(once) != once {
			t.Errorf("NormalizeProcessName(%q) = %q, which normalizes to %q", input, once, NormalizeProcessName(once))
		}
	})
}
