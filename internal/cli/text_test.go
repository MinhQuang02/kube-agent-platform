package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"tickets/close_ticket":   "tickets/close_ticket",
		"Đã gửi ❤️ 你好 �":         "Đã gửi ❤️ 你好 �",
		"a\nb\tc\rd":             `a\nb\tc\rd`,
		"\x1b[2Jcleared":         `\u001b[2Jcleared`,
		"\u009b2Jcleared":        `\u009b2Jcleared`,
		"user\u202emoc.elpmaxe@": `user\u202emoc.elpmaxe@`,
		"pay\u200bpal\u3164":     `pay\u200bpal\u3164`,
		"tag\U000e0041":          `tag\U000e0041`,
		"byte\x9b2J":             `byte\x9b2J`,
	} {
		if got := oneLine(in); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// An agent chooses the text of its command lines and model names, which must
// not control the terminal of the operator or forge lines of the output.
func TestOutputEscapesTextOfAgents(t *testing.T) {
	proc := &event.Process{Binary: "/bin/sh", Parent: "/tmp/a\nb", Arguments: "-c \x1b[2K\x1b[1A\n+0.000s  ToolCall  tickets/list  allowed"}
	r := &recordsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "run-1", Namespace: "team-a"},
		Agent:      "builder", StartedAt: started, LastStepAt: started,
		Steps: []event.Step{
			{Time: started, Kind: event.KindProcessExec, Process: proc, Decision: event.Decision{Allowed: true}},
			{Time: started, Kind: event.KindModelCall, Provider: "openai", Model: "m\u202e\x1b]0;x\x07", Decision: event.Decision{Reason: "model \x1b[8m is not granted"}},
		},
		Summary: recordsv1alpha1.RunSummary{Steps: 1, RuntimeEvents: 1},
	}
	var out strings.Builder
	printRun(textWriter{&out}, r, started.Add(time.Minute))
	if strings.ContainsAny(out.String(), "\x1b\x07\u202e") {
		t.Errorf("output controls the terminal: %q", out.String())
	}
	if _, timeline, _ := strings.Cut(out.String(), "DETAILS\n"); strings.Count(timeline, "\n") != len(r.Steps) {
		t.Errorf("timeline has a forged line:\n%s", timeline)
	}

	// Programs read the recorded text.
	out.Reset()
	if err := printObject(textWriter{&out}, "json", r); err != nil {
		t.Fatal(err)
	}
	var decoded recordsv1alpha1.Run
	if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil || decoded.Steps[1].Model != r.Steps[1].Model {
		t.Errorf("JSON output changed the model to %q: %v", decoded.Steps[1].Model, err)
	}
}

func TestStepDetailsOfAFallback(t *testing.T) {
	st := event.Step{Kind: event.KindModelCall, Provider: "openai", Model: "gpt-5-mini", StatusCode: 200,
		Fallback: &event.Fallback{RequestedModel: "gpt-5", Budget: "team"}, Decision: event.Decision{Allowed: true}}
	if got, want := stepDetails(&st), "gpt-5 requested, replaced by budget team, HTTP 200"; got != want {
		t.Errorf("details = %q, want %q", got, want)
	}
}
