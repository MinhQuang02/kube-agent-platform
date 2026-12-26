//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// TestAnomalies checks that an agent's first use of a tool and a run with far
// more tool calls than its earlier runs are reported. The platform under test
// has no learning period and compares runs with at least three others; see
// helm-values.yaml.
func TestAnomalies(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "habitual"},
		Spec: kapv1alpha1.AgentSpec{
			Tools: []kapv1alpha1.ToolAccess{{Server: "mock-tools", Allow: []string{"echo", "whoami"}}},
		},
	}
	// The first task makes the agent's history: runs with one call each. The
	// second uses another tool, in a run with many calls.
	runTask(t, ns, agent, `
if [ -z "${KAP_TASK_INPUT:-}" ]; then
  for i in 1 2 3 4; do tool "usual-$i" "usual-$i" echo "{\"n\":$i}"; done
else
  i=0
  while [ $i -lt 12 ]; do i=$((i+1)); tool "burst-$i" burst whoami "{\"n\":$i}"; done
fi
`)
	for i := 1; i <= 4; i++ {
		recordedSteps(t, ns, fmt.Sprintf("usual-%d", i), 2)
	}
	if got := anomalies(t, ns); len(got) != 0 {
		t.Fatalf("anomalies of a new agent = %+v", got)
	}

	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "burst", Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent.Name, Input: "burst"},
	}
	if err := c.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, ns, task.Name)

	var newAccess, outlier *recordsv1alpha1.Anomaly
	eventually(t, "the anomalies of the second task", func(context.Context) error {
		got := anomalies(t, ns)
		for i := range got {
			a := &got[i]
			switch {
			case a.Access != nil && a.Access.Target == "mock-tools/whoami":
				newAccess = a
			case a.Metric != nil && a.Metric.Name == "toolCalls" && a.Run == "burst":
				outlier = a
			}
		}
		if newAccess == nil || outlier == nil {
			return fmt.Errorf("anomalies = %+v", got)
		}
		return nil
	})
	if newAccess.Type != recordsv1alpha1.AnomalyNewAccess || newAccess.Agent != "habitual" || newAccess.Run != "burst" || newAccess.Access.Kind != "Tool" {
		t.Errorf("new access = %+v", newAccess)
	}
	if m := outlier.Metric; m.Value != 12 || m.Percentile95 != 1 || m.Runs < 4 {
		t.Errorf("run outlier = %+v", m)
	}
	eventually(t, "events of the anomalies", func(ctx context.Context) error {
		for _, reason := range []string{"NewAccess", "RunOutlier"} {
			events, err := clientset.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
				FieldSelector: "involvedObject.kind=Agent,involvedObject.name=habitual,reason=" + reason,
			})
			if err != nil {
				return err
			}
			if len(events.Items) == 0 {
				return fmt.Errorf("no %s event", reason)
			}
		}
		return nil
	})
}

func anomalies(t *testing.T, ns string) []recordsv1alpha1.Anomaly {
	t.Helper()
	raw, err := clientset.Discovery().RESTClient().Get().
		AbsPath("/apis/records.kap.dev/v1alpha1/namespaces/" + ns + "/anomalies").DoRaw(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	list := &recordsv1alpha1.AnomalyList{}
	if err := json.Unmarshal(raw, list); err != nil {
		t.Fatal(err)
	}
	return list.Items
}
