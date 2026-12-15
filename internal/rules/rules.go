// Package rules defines the form in which a block stores its sites and apps.
//
// The database saves every value in this form, and every enforcement layer
// applies the same functions again before it blocks anything. Both functions
// are idempotent, so saving a value in this form never changes what it blocks.
package rules

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// urlScheme matches a lowercase input that starts with a URL scheme and "://",
// such as "https://".
var urlScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)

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

	// Strip any path, for example in "example.com/foo".
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}

	// Strip a port such as the one in "example.com:443". Cutting at the first
	// colon leaves none behind, so a second pass changes nothing. An IPv6
	// address without brackets, such as "2001:db8::1", has several colons and
	// names no host that a layer can block.
	if !strings.Contains(s, "]") {
		if strings.Count(s, ":") > 1 {
			return ""
		}
		if i := strings.IndexByte(s, ':'); i >= 0 {
			s = s[:i]
		}
	}

	// Strip every trailing dot and space, as in "example.com." or
	// "example.com. ".
	return strings.TrimRightFunc(s, func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
}

// NormalizeProcessName returns the form of a process name that blocking
// compares: lowercase, without surrounding whitespace, which no process name
// has. It returns "" for a blank name.
func NormalizeProcessName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// Domains returns the domains to save or remove for the given arguments, as
// NormalizeDomain gives them and without repeats. See normalizeAll.
func Domains(args []string) ([]string, error) {
	return normalizeAll(args, "domain", NormalizeDomain)
}

// ProcessNames returns the process names to save or remove for the given
// arguments, as NormalizeProcessName gives them and without repeats. See
// normalizeAll.
func ProcessNames(args []string) ([]string, error) {
	return normalizeAll(args, "process name", NormalizeProcessName)
}

// normalizeAll applies normalize to each argument and drops repeats, so a
// value given twice is added or removed once. It rejects an argument that is
// blank after normalization, such as "https://", because no enforcement layer
// could block it. The error quotes that argument as given.
func normalizeAll(args []string, kind string, normalize func(string) string) ([]string, error) {
	values := make([]string, 0, len(args))
	seen := make(map[string]bool, len(args))
	for _, arg := range args {
		value := normalize(arg)
		if value == "" {
			return nil, fmt.Errorf("invalid %s %q: it names nothing to block", kind, arg)
		}
		if !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values, nil
}
