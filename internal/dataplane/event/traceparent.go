package event

import (
	"crypto/sha256"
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

// String formats the trace context as a traceparent header value.
func (tc TraceContext) String() string {
	flags := "00"
	if tc.Sampled {
		flags = "01"
	}
	return "00-" + hex.EncodeToString(tc.TraceID[:]) + "-" + hex.EncodeToString(tc.SpanID[:]) + "-" + flags
}

// Trace and span IDs are derived from what they identify, so that the sidecar
// can refer to spans that the server exports later.

// StepContext returns the trace context of a step of a run, which has the
// given trace context if a request with one started it.
func StepContext(run RunRef, traceParent, stepID string) TraceContext {
	tc, ok := ParseTraceParent(traceParent)
	if !ok {
		tc = TraceContext{TraceID: RunTraceID(run), Sampled: true}
	}
	tc.SpanID = StepSpanID(stepID)
	return tc
}

// RunTraceID returns the trace of a run that no traced request started.
func RunTraceID(run RunRef) (id [16]byte) {
	copy(id[:], deriveID("trace", run.Namespace, run.Agent, run.Run))
	return id
}

// RunSpanID returns the span of a run.
func RunSpanID(run RunRef) (id [8]byte) {
	copy(id[:], deriveID("run", run.Namespace, run.Agent, run.Run))
	return id
}

// StepSpanID returns the span of a step.
func StepSpanID(stepID string) (id [8]byte) {
	copy(id[:], deriveID("step", stepID))
	return id
}

// StepTraceID returns the trace of a step outside any run.
func StepTraceID(stepID string) (id [16]byte) {
	copy(id[:], deriveID("trace-step", stepID))
	return id
}

func deriveID(kind string, parts ...string) []byte {
	h := sha256.New()
	h.Write([]byte("kap/" + kind))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	sum := h.Sum(nil)
	// IDs must not be all zeros.
	sum[15] |= 1
	sum[7] |= 1
	return sum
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
