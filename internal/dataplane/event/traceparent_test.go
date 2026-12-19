package event

import (
	"encoding/hex"
	"testing"
)

func TestParseTraceParent(t *testing.T) {
	tc, ok := ParseTraceParent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if !ok || hex.EncodeToString(tc.TraceID[:]) != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		hex.EncodeToString(tc.SpanID[:]) != "00f067aa0ba902b7" || !tc.Sampled {
		t.Fatalf("parsed = %+v, %v", tc, ok)
	}
	if tc, ok := ParseTraceParent("cc-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00-future"); !ok || tc.Sampled {
		t.Errorf("future version = %+v, %v", tc, ok)
	}
	for _, bad := range []string{
		"",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra",
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
		"00_4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"cc-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00x",
	} {
		if _, ok := ParseTraceParent(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
