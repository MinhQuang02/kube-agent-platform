// Package redact removes credentials, and what operators describe with patterns, from
// recorded payloads.
package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Marker replaces what is removed.
const Marker = "[REDACTED]"

// maxName is the length up to which names of settings are compared.
const maxName = 64

// maxNesting limits how deeply JSON in strings of JSON is decoded.
const maxNesting = 4

// credential is a format of credentials in text.
type credential struct {
	pattern     *regexp.Regexp
	replacement string
	// hints are lower case texts of which one is part of every match. They save
	// evaluating the pattern for most texts.
	hints []string
}

var credentials = []credential{
	{
		pattern:     regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`),
		replacement: Marker,
		hints:       []string{"private key"},
	},
	{
		pattern:     regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`),
		replacement: Marker,
		hints:       []string{"eyj"},
	},
	{
		pattern: regexp.MustCompile(`\b(?:` + strings.Join([]string{
			`(?:AKIA|ASIA)[A-Z0-9]{16}`,            // AWS
			`gh[opsur]_[A-Za-z0-9]{20,}`,           // GitHub
			`github_pat_[A-Za-z0-9_]{20,}`,         //
			`glpat-[A-Za-z0-9_-]{20,}`,             // GitLab
			`xox[abeoprs]-[A-Za-z0-9-]{10,}`,       // Slack
			`sk-[A-Za-z0-9_-]{20,}`,                // model providers
			`[rs]k_(?:live|test)_[A-Za-z0-9]{16,}`, // Stripe
			`AIza[A-Za-z0-9_-]{35}`,                // Google
			`npm_[A-Za-z0-9]{36}`,                  //
		}, "|") + `)`),
		replacement: Marker,
		hints:       []string{"akia", "asia", "gho_", "ghp_", "ghs_", "ghu_", "ghr_", "github_pat_", "glpat-", "xox", "sk-", "k_live_", "k_test_", "aiza", "npm_"},
	},
	{
		pattern:     regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`),
		replacement: "${1}" + Marker,
		hints:       []string{"bearer"},
	},
	{
		// The password of a URL.
		pattern:     regexp.MustCompile(`(://[^\s:/@"']*:)[^\s/@"']+@`),
		replacement: "${1}" + Marker + "@",
		hints:       []string{"://"},
	},
}

// secretNames are the ends of the names of fields that hold credentials, in lower case
// and without separators.
var secretNames = []string{
	"password", "passwd", "passphrase", "pwd", "secret", "token", "authorization", "credential", "credentials", "cookie",
	"apikey", "accesskey", "privatekey", "secretkey",
}

// pageTokens are the ends of the names of fields that hold positions in lists.
var pageTokens = []string{"pagetoken", "nexttoken", "continuetoken", "continuationtoken", "synctoken"}

var separators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")

func isSecret(name string) bool {
	name = separators.Replace(strings.ToLower(name))
	for _, s := range pageTokens {
		if strings.HasSuffix(name, s) {
			return false
		}
	}
	for _, s := range secretNames {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// assignments redacts the values of settings, headers and the like whose names are those of
// credentials, such as DB_PASSWORD=value and --password value.
func assignments(s string) string {
	var out strings.Builder
	done := 0
	flag := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '=', ':':
		case '-':
			flag = flag || strings.HasPrefix(s[i:], "--")
			continue
		case ' ':
			// A space separates only the flags of a command line from their values.
			if !flag {
				continue
			}
			flag = false
		default:
			continue
		}
		name := lastWord(s[done:i])
		if s[i] == ' ' && !strings.HasPrefix(name, "--") || !isSecret(name) {
			continue
		}
		start, end := assigned(s, i+1)
		if start == end {
			continue
		}
		out.WriteString(s[done:start])
		out.WriteString(Marker)
		done, i = end, end-1
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// lastWord returns the word at the end of a text, which may be quoted.
func lastWord(s string) string {
	s = strings.TrimRight(s, " \t")
	s = strings.TrimRight(s, `"'\`)
	i := len(s)
	for i > 0 && len(s)-i < maxName && isWord(s[i-1]) {
		i--
	}
	return s[i:]
}

func isWord(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == '.'
}

// assigned returns the range of the value that begins at a position.
func assigned(s string, i int) (start, end int) {
	if i < len(s) && s[i] == '=' {
		i++
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i == len(s) || strings.HasPrefix(s[i:], Marker) {
		return i, i
	}
	if quote := s[i]; quote == '"' || quote == '\'' {
		for end = i + 1; end < len(s) && s[end] != quote; end++ {
			if s[end] == '\\' {
				end++
			}
		}
		return i, min(end+1, len(s))
	}
	if strings.HasPrefix(s[i:], `\"`) {
		// JSON in a string that is not valid JSON.
		if n := strings.Index(s[i+2:], `\"`); n >= 0 {
			return i, i + n + 4
		}
		return i, len(s)
	}
	end = word(s, i)
	switch strings.ToLower(s[i:end]) {
	case "basic", "bearer", "digest", "token":
		// The scheme of a header.
		if next := end + 1; next < len(s) && s[end] == ' ' && word(s, next) > next {
			end = word(s, next)
		}
	case "{", "[", "|", ">":
		// A structure or a block follows.
		return i, i
	}
	return i, end
}

// word returns the end of the value without spaces that begins at a position.
func word(s string, i int) int {
	if n := strings.IndexAny(s[i:], " \t\r\n\"',;&"); n >= 0 {
		return i + n
	}
	return len(s)
}

// Redactor removes credentials and the matches of its patterns. The zero value removes
// credentials only.
type Redactor struct {
	patterns []*regexp.Regexp
}

// New returns a redactor that also removes the matches of RE2 patterns.
func New(patterns ...string) (*Redactor, error) {
	return (&Redactor{}).With(patterns...)
}

// With returns a redactor with more patterns.
func (r *Redactor) With(patterns ...string) (*Redactor, error) {
	out := &Redactor{patterns: append([]*regexp.Regexp(nil), r.patterns...)}
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern %q: %w", p, err)
		}
		out.patterns = append(out.patterns, re)
	}
	return out, nil
}

// Text redacts a text.
func (r *Redactor) Text(s string) string {
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	for i := range credentials {
		c := &credentials[i]
		for _, hint := range c.hints {
			if strings.Contains(lower, hint) {
				s = c.pattern.ReplaceAllString(s, c.replacement)
				break
			}
		}
	}
	s = assignments(s)
	for _, p := range r.patterns {
		s = p.ReplaceAllStringFunc(s, func(match string) string {
			if match == "" {
				return match
			}
			return Marker
		})
	}
	return s
}

// JSON redacts the strings and numbers of a JSON value: those that have the name of a
// credential, and what Text redacts of the others, including in strings that hold JSON.
// It returns the value as it is if there is nothing to redact, and nil if it is not
// valid JSON.
func (r *Redactor) JSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	out, changed, ok := r.document(raw, 0)
	switch {
	case !ok:
		return nil
	case !changed:
		return raw
	}
	return out
}

func (r *Redactor) document(raw []byte, nesting int) (out []byte, changed, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	// Numbers keep their form.
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false, false
	}
	v, changed = r.value(v, false, nesting)
	if !changed {
		return raw, false, true
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, false, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true, true
}

// value redacts a decoded JSON value in place. All values in a secret one are secret.
func (r *Redactor) value(v any, secret bool, nesting int) (any, bool) {
	changed := false
	switch v := v.(type) {
	case map[string]any:
		for name, field := range v {
			if out, ok := r.value(field, secret || isSecret(name), nesting); ok {
				v[name], changed = out, true
			}
		}
		return v, changed
	case []any:
		for i := range v {
			if out, ok := r.value(v[i], secret, nesting); ok {
				v[i], changed = out, true
			}
		}
		return v, changed
	case json.Number:
		if secret || r.Text(v.String()) != v.String() {
			return Marker, true
		}
		return v, false
	case string:
		if v == "" || v == Marker {
			return v, false
		}
		if secret {
			return Marker, true
		}
		if t := strings.TrimSpace(v); nesting < maxNesting && t != "" && (t[0] == '{' || t[0] == '[') {
			if out, changed, ok := r.document([]byte(v), nesting+1); ok {
				return string(out), changed
			}
		}
		out := r.Text(v)
		return out, out != v
	default:
		return v, false
	}
}
