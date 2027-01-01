package event

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Bounds of the strings of a step, in bytes. IDs and names are part of database
// keys, whose size is limited.
const (
	maxID        = 256
	maxName      = 512
	maxPath      = 1024
	maxText      = 4 << 10
	maxArguments = 16 << 10
	// maxCount bounds the numbers that are added up over the steps of an agent.
	maxCount = 1_000_000_000_000
)

// Bound makes a step recordable whatever the agent and the servers that it called
// put into it: it replaces characters that the database cannot store, and limits
// the size of strings and numbers. Without it, an agent could keep the steps that
// are recorded together with such a step out of its records.
func (s *Step) Bound() {
	for _, id := range []*string{&s.ID, &s.RunID, &s.Pod, &s.Revision, &s.TraceParent, &s.TaskID, &s.ContextID, &s.TaskState, &s.PeerRun} {
		*id = BoundID(*id)
	}
	for _, name := range []*string{(*string)(&s.Kind), (*string)(&s.Mode), &s.Namespace, &s.Agent, &s.Provider, &s.Model, &s.Endpoint,
		&s.Server, &s.Tool, &s.Peer, &s.Method, &s.Host, &s.Operation, (*string)(&s.Decision.Source), &s.Decision.Policy,
		&s.Decision.Rule, &s.Decision.Limit, &s.Decision.Budget} {
		*name = boundText(*name, maxName)
	}
	s.Path = boundText(s.Path, maxPath)
	s.Error = boundText(s.Error, maxText)
	s.Decision.Reason = boundText(s.Decision.Reason, maxText)
	s.Port, s.StatusCode = clamp(s.Port), clamp(s.StatusCode)
	s.DurationMS = min(max(s.DurationMS, 0), maxCount)

	// Steps of a run share these.
	if o := s.Origin; o != nil {
		b := *o
		for _, r := range []*RunRef{&b.Parent, &b.Root} {
			r.Namespace, r.Agent, r.Run = boundText(r.Namespace, maxName), boundText(r.Agent, maxName), BoundID(r.Run)
		}
		s.Origin = &b
	}
	if u := s.User; u != nil {
		s.User = &User{Issuer: boundText(u.Issuer, maxName), Subject: boundText(u.Subject, maxName), Name: boundText(u.Name, maxName)}
	}
	if u := s.Usage; u != nil {
		b := *u
		for _, n := range []*int64{&b.InputTokens, &b.CachedInputTokens, &b.CacheWriteTokens, &b.OutputTokens, &b.CostMicros} {
			*n = min(max(*n, 0), maxCount)
		}
		s.Usage = &b
	}
	if f := s.Fallback; f != nil {
		s.Fallback = &Fallback{RequestedModel: boundText(f.RequestedModel, maxName), Budget: boundText(f.Budget, maxName)}
	}
	if a := s.Approval; a != nil {
		b := *a
		b.ID, b.State, b.Reviewer, b.Reason = BoundID(b.ID), boundText(b.State, maxName), boundText(b.Reviewer, maxName), boundText(b.Reason, maxText)
		s.Approval = &b
	}
	if p := s.Process; p != nil {
		b := *p
		b.Container, b.Arguments = boundText(b.Container, maxName), boundText(b.Arguments, maxArguments)
		b.Binary, b.Cwd, b.Parent = boundText(b.Binary, maxPath), boundText(b.Cwd, maxPath), boundText(b.Parent, maxPath)
		s.Process = &b
	}
	s.Request, s.Response = storableJSON(s.Request), storableJSON(s.Response)
}

// BoundID returns an ID as it is recorded. Long IDs are shortened such that
// different IDs stay different.
func BoundID(id string) string { return boundText(id, maxID) }

func clamp(n int) int { return min(max(n, 0), 1<<16) }

// boundText replaces invalid and NUL characters, and shortens text that is longer
// than limit bytes. The end of shortened text identifies what it was.
func boundText(s string, limit int) string {
	original := s
	if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(strings.ToValidUTF8(s, string(utf8.RuneError)), "\x00", string(utf8.RuneError))
	}
	if len(s) <= limit {
		return s
	}
	sum := sha256.Sum256([]byte(original))
	suffix := "~" + hex.EncodeToString(sum[:8])
	end := limit - len(suffix)
	for !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + suffix
}

// storableJSON returns a document without the escape sequences that the database
// does not accept: NUL characters and surrogates without a pair.
func storableJSON(raw json.RawMessage) json.RawMessage {
	if !hasUnstorableEscape(raw) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	// Decoding replaces the surrogates.
	out, err := json.Marshal(withoutNUL(v))
	if err != nil {
		return nil
	}
	return out
}

func withoutNUL(v any) any {
	replace := func(s string) string { return strings.ReplaceAll(s, "\x00", string(utf8.RuneError)) }
	switch v := v.(type) {
	case string:
		return replace(v)
	case []any:
		for i := range v {
			v[i] = withoutNUL(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[replace(k)] = withoutNUL(e)
		}
		return out
	}
	return v
}

func hasUnstorableEscape(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		r := escapedRune(raw[i:])
		if r < 0 {
			continue
		}
		i += 4
		if r == 0 {
			return true
		}
		if utf16.IsSurrogate(r) {
			if i+1 >= len(raw) || raw[i+1] != '\\' || utf16.DecodeRune(r, escapedRune(raw[i+2:])) == utf8.RuneError {
				return true
			}
			i += 6
		}
	}
	return false
}

// escapedRune returns the character of an escape sequence of the form uXXXX, or -1.
func escapedRune(b []byte) rune {
	if len(b) < 5 || b[0] != 'u' {
		return -1
	}
	n, err := strconv.ParseUint(string(b[1:5]), 16, 16)
	if err != nil {
		return -1
	}
	return rune(n)
}
