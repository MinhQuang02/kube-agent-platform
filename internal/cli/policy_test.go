package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
)

const policies = `apiVersion: v1
kind: ConfigMap
metadata:
  name: unrelated
---
apiVersion: kap.dev/v1beta1
kind: AgentPolicy
metadata:
  name: refund-limits
  namespace: team-a
spec:
  rules:
    - name: large
      action: Deny
      match:
        tools: ["shop/refund"]
      when: request.tool.arguments.amount > 100
---
apiVersion: kap.dev/v1alpha1
kind: AgentPolicy
metadata:
  name: no-web
spec:
  rules:
    - name: web
      action: Deny
      match:
        hosts: ["*"]
`

func TestSimulatePolicy(t *testing.T) {
	api, kap := setup(t)
	file := filepath.Join(t.TempDir(), "policies.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(policies)
	sent := func() recordsv1beta1.PolicySimulation {
		t.Helper()
		var sim recordsv1beta1.PolicySimulation
		if err := json.Unmarshal([]byte(strings.TrimPrefix(api.patches[len(api.patches)-1], "application/json ")), &sim); err != nil {
			t.Fatal(err)
		}
		return sim
	}

	code, out, errOut := kap("policy", "simulate", "refund-limits", "-f", file, "--since", "168h", "--agent", "triage")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"Evaluated 40 requests of 2 agents, from 2026-12-12 10:00 UTC to 2026-12-19 10:00 UTC.", "Earlier requests were left out",
		"3    would have been denied", "31   would have had the same outcome", "large   Deny     4         1        5",
		"billing   10         0        0      0         0", "Denied    120m   triage   run-1   ToolCall   shop/refund   large",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if sim := sent(); sim.Spec.PolicyName != "refund-limits" || sim.Spec.Agent != "triage" || sim.Spec.Period.Hours() != 168 ||
		len(sim.Spec.Policy.Rules) != 1 || sim.Spec.Policy.Rules[0].Name != "large" {
		t.Errorf("request = %+v", sim)
	}

	_, out, _ = kap("policy", "simulate", "no-web", "-f", file, "-o", "json")
	var result recordsv1beta1.PolicySimulation
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Status == nil || result.Status.Denied != 3 {
		t.Errorf("JSON output = %s, %v", out, err)
	}

	if code, _, errOut := kap("policy", "simulate", "guardrails"); code != 0 {
		t.Fatalf("policy of the cluster: exit %d: %s", code, errOut)
	}
	if sim := sent(); sim.Spec.PolicyName != "guardrails" || sim.Spec.Policy.Rules[0].Name != "from-the-cluster" || sim.Spec.Period.Hours() != 24 {
		t.Errorf("request = %+v", sim)
	}

	for name, tt := range map[string]struct {
		file string
		args []string
		want string
	}{
		"several policies":  {policies, []string{"-f", file}, "name one of them: refund-limits, no-web"},
		"unknown policy":    {policies, []string{"other", "-f", file}, "no AgentPolicy named other"},
		"no policy":         {"kind: ConfigMap\napiVersion: v1\n", []string{"-f", file}, "has no AgentPolicy"},
		"misspelled field":  {strings.Replace(policies, "tools:", "tool:", 1), []string{"refund-limits", "-f", file}, `unknown field "tool"`},
		"other namespace":   {policies, []string{"refund-limits", "-f", file, "-n", "team-b"}, "team-a, not team-b"},
		"neither":           {policies, nil, "--filename"},
		"no period":         {policies, []string{"refund-limits", "--since", "0s"}, "--since must be positive"},
		"not in the server": {policies, []string{"missing"}, "not found"},
	} {
		write(tt.file)
		if code, _, errOut := kap(append([]string{"policy", "simulate"}, tt.args...)...); code == 0 || !strings.Contains(errOut, tt.want) {
			t.Errorf("%s: exit %d: %s, want %q", name, code, errOut, tt.want)
		}
	}
}
