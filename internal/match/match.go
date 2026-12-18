// Package match implements the name and host pattern matching used by agent
// capabilities and policy rules.
package match

import "strings"

// Glob reports whether name matches pattern. A '*' in the pattern matches any
// sequence of characters, including '/', and '?' matches exactly one character.
// All other characters match themselves. Matching is case-sensitive.
func Glob(pattern, name string) bool {
	p, n := 0, 0
	starP, starN := -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case p < len(pattern) && pattern[p] == '*':
			starP, starN = p, n
			p++
		case starP >= 0:
			p = starP + 1
			starN++
			n = starN
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// AnyGlob reports whether name matches at least one pattern.
func AnyGlob(patterns []string, name string) bool {
	for _, p := range patterns {
		if Glob(p, name) {
			return true
		}
	}
	return false
}

// Host reports whether host matches pattern. A pattern is either an exact host
// name or a wildcard of the form "*.example.com", which matches any subdomain of
// example.com but not example.com itself. Matching is case-insensitive and
// ignores a trailing dot on the host.
func Host(pattern, host string) bool {
	pattern = strings.ToLower(pattern)
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if suffix, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+suffix) && len(host) > len(suffix)+1
	}
	return pattern == host
}

// AnyHost reports whether host matches at least one pattern.
func AnyHost(patterns []string, host string) bool {
	for _, p := range patterns {
		if Host(p, host) {
			return true
		}
	}
	return false
}
