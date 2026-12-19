package event

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func TestFromPolicy(t *testing.T) {
	d := FromPolicy(policy.Decision{
		Source: policy.SourcePolicy, Reason: "no", Policy: "team-a/p", Rule: "r",
		Matches: []policy.RuleMatch{{Policy: "team-a/p", Rule: "r", Action: kapv1alpha1.RuleActionDeny}},
	})
	if d.Allowed || d.Source != policy.SourcePolicy || d.Policy != "team-a/p" || d.Rule != "r" || len(d.Matches) != 1 {
		t.Errorf("FromPolicy() = %+v", d)
	}
}

func TestLogSink(t *testing.T) {
	var buf bytes.Buffer
	sink := LogSink{Logger: slog.New(slog.NewJSONHandler(&buf, nil))}
	sink.Emit(Step{
		Kind: KindModelCall, Namespace: "team-a", Agent: "triage", RunID: "r1",
		Provider: "openai", Model: "gpt-5-mini",
		Usage:    &Usage{InputTokens: 10, CachedInputTokens: 5, OutputTokens: 3, CostMicros: 42},
		Decision: Decision{Allowed: true},
	})
	sink.Emit(Step{Kind: KindToolCall, Namespace: "team-a", Agent: "triage", Server: "tickets", Tool: "delete", Decision: Decision{Reason: "denied"}})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d records", len(lines))
	}
	var model, tool map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &model)
	_ = json.Unmarshal([]byte(lines[1]), &tool)
	if model["agent"] != "team-a/triage" || model["model"] != "gpt-5-mini" || model["inputTokens"] != float64(15) || model["costMicros"] != float64(42) {
		t.Errorf("model call record = %v", model)
	}
	if tool["tool"] != "delete" || tool["allowed"] != false || tool["reason"] != "denied" {
		t.Errorf("tool call record = %v", tool)
	}
}

func TestStepJSONOmitsEmptyFields(t *testing.T) {
	b, err := json.Marshal(Step{Kind: KindEgress, Host: "pypi.org", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"usage", "provider", "request", "runUsage"} {
		if strings.Contains(string(b), `"`+field+`"`) {
			t.Errorf("%s present in %s", field, b)
		}
	}
}
