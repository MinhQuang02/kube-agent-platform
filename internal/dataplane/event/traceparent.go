package event

import (
	"encoding/hex"
	"strings"
)

// TraceContext is a parsed W3C trace context.
type TraceContext struct {
	TraceID [16]byte
	SpanID  [8]byte
	Sampled bool
}

// ParseTraceParent parses a W3C traceparent header value. It accepts version
// 00 and, as the specification requires, the known fields of later versions.
func ParseTraceParent(s string) (TraceContext, bool) {
	var tc TraceContext
	s = strings.TrimSpace(s)
	if len(s) < 55 || s[2] != '-' || s[35] != '-' || s[52] != '-' {
		return tc, false
	}
	version := s[:2]
	if version == "ff" || !isLowerHex(version) || (version == "00" && len(s) != 55) || (len(s) > 55 && s[55] != '-') {
		return tc, false
	}
	traceID, spanID, flags := s[3:35], s[36:52], s[53:55]
	if !isLowerHex(traceID) || !isLowerHex(spanID) || !isLowerHex(flags) {
		return tc, false
	}
	_, _ = hex.Decode(tc.TraceID[:], []byte(traceID))
	_, _ = hex.Decode(tc.SpanID[:], []byte(spanID))
	if tc.TraceID == ([16]byte{}) || tc.SpanID == ([8]byte{}) {
		return tc, false
	}
	var f [1]byte
	_, _ = hex.Decode(f[:], []byte(flags))
	tc.Sampled = f[0]&1 == 1
	return tc, true
}

func isLowerHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
