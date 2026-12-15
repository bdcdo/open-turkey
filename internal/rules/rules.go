// Package rules defines the form in which a block stores its sites and apps.
//
// The database saves every value in this form, and every enforcement layer
// applies the same functions again before it blocks anything. Both functions
// are idempotent, so saving a value in this form never changes what it blocks.
package rules

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// urlScheme matches a lowercase input that starts with a URL scheme and "://",
// such as "https://".
var urlScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)

// NormalizeDomain extracts a lowercase host name from a domain or URL. It
// returns a valid host name (see isHostName) or "". It returns "" when the
// input names no host, for example "https://", "/", a URL that does not parse,
// an IPv6 address or blank input, and when what is left holds a character
// that no host name has, such as a space, a newline or "#". The hosts file
// writes each value on a line of its own, so a value that kept a newline would
// add a line to it.
func NormalizeDomain(input string) string {
	s := strings.TrimSpace(strings.ToLower(input))
	if s == "" {
		return ""
	}

	// Extract the host from a full URL. A URL without a host, such as
	// "https://", or one that does not parse, such as "https://exa mple.com",
	// names nothing to block. A "://" later in the input, as in
	// "example.com/?next=https://x.com", does not start a URL. url.Parse
	// decodes escapes such as "%C3%89" ("É") or "%C2%A0" (a no-break space)
	// in the host, so the host is lowercased and trimmed again.
	if urlScheme.MatchString(s) {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return ""
		}
		s = strings.TrimSpace(strings.ToLower(u.Host))
	}

	// Strip any path, query or fragment, as in "example.com/foo",
	// "example.com?ref=x" or "example.com#top".
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}

	// Strip a port such as the one in "example.com:443". An IPv6 address, such
	// as "2001:db8::1" or "[::1]:80", has several colons and names no host
	// that a layer can block: /etc/hosts maps names, not addresses, and the
	// firewall blocks only IPv4.
	if strings.Count(s, ":") > 1 {
		return ""
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}

	// Strip every leading and trailing dot and space, as in ".example.com" or
	// "example.com. ", and a leading "*." wildcard, as in "*.example.com".
	// Every layer that blocks example.com also blocks its subdomains, or
	// blocks www.example.com in the hosts file, so "*.example.com" blocks at
	// least what Firefox blocked for it before.
	s = strings.TrimFunc(s, func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
	for strings.HasPrefix(s, "*.") {
		s = strings.TrimLeft(s[1:], ".")
	}
	if !isHostName(s) {
		return ""
	}
	return s
}

// maxHostNameLen and maxLabelLen are the limits of a DNS name in bytes (RFC
// 1035): 253 for the name written with dots and 63 for each label.
const (
	maxHostNameLen = 253
	maxLabelLen    = 63
)

// isHostName reports whether s is a lowercase host name: labels of 1 to 63
// bytes, separated by dots and 253 bytes in all. A label holds letters, digits,
// hyphens and underscores and neither starts nor ends with a hyphen. An IPv4
// address such as "192.0.2.1" is a host name too, and the firewall blocks it.
//
// Letters and digits may be Unicode, as in "café.com", because the CLI has
// always saved them. A combining mark, as in the decomposed "é", counts as a
// letter. Spaces, control and format characters, punctuation and symbols
// never do, so a host name cannot add a line or a comment to /etc/hosts. DNS
// limits the length of the ASCII form of a Unicode name ("xn--..."), which can
// be shorter than its UTF-8 bytes, so only an ASCII name has its length
// checked.
func isHostName(s string) bool {
	ascii := !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
	if s == "" || ascii && len(s) > maxHostNameLen {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || ascii && len(label) > maxLabelLen ||
			strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			switch {
			case 'a' <= r && r <= 'z', '0' <= r && r <= '9', r == '-', r == '_':
			case r > unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)):
			default:
				return false
			}
		}
	}
	return true
}

// NormalizeProcessName returns the form of a process name that blocking
// compares: lowercase, without surrounding whitespace, which no process name
// has. It returns "" for a blank name.
func NormalizeProcessName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
