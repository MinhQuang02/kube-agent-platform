//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// budgetScript calls the model six times and prints the status codes.
const budgetScript = `
for i in 1 2 3 4 5 6; do
  code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$OPENAI_BASE_URL/chat/completions" \
    -H 'Content-Type: application/json' -d '{"model":"mock-1","messages":[{"role":"user","content":"hi"}]}')
  printf '%s ' "$code"
done
echo
`

// fallbackScript calls a model seven times and prints the models that answered, or the
// error.
const fallbackScript = `
for i in 1 2 3 4 5 6 7; do
  curl -sS -X POST "$OPENAI_BASE_URL/chat/completions" -H 'Content-Type: application/json' \
    -d '{"model":"mock-large","messages":[{"role":"user","content":"hi"}]}' |
    grep -oE '"model":"[^"]*"|kap_budget_exhausted' | head -1 | tr '\n' ' '
done
echo
`

// TestModelFallback requires the server to be connected to a database.
func TestModelFallback(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	baseURL := deployMockLLM(t, ns)
	price := &kapv1alpha1.ModelPricing{InputPerMillionTokens: "1", OutputPerMillionTokens: "1"}
	budget := &kapv1alpha1.AgentBudget{
		ObjectMeta: metav1.ObjectMeta{Name: "team", Namespace: ns},
		Spec: kapv1alpha1.AgentBudgetSpec{
			// Every completion uses 17 tokens: the third call reaches 40 percent, and the
			// sixth the limit.
			Period: kapv1alpha1.BudgetPeriodDaily, Limit: kapv1alpha1.BudgetLimit{Tokens: ptr.To[int64](100)},
			ModelFallback: &kapv1alpha1.ModelFallback{AtPercent: 40, Models: []kapv1alpha1.ModelReplacement{{Provider: "mock", With: "mock-small"}}},
		},
	}
	for _, obj := range []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mock-llm", Namespace: ns}, StringData: map[string]string{"api-key": providerKey}},
		&kapv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "mock", Namespace: ns},
			Spec: kapv1alpha1.ModelProviderSpec{
				Type: kapv1alpha1.ProviderTypeOpenAI, BaseURL: baseURL,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "mock-llm", Key: "api-key"},
				Models:         []kapv1alpha1.ModelDefinition{{Name: "mock-large", Pricing: price}, {Name: "mock-small", Pricing: price}},
			},
		},
		budget,
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "spender", Namespace: ns},
			Spec: kapv1alpha1.AgentSpec{
				Mode:   kapv1alpha1.AgentModeTask,
				Models: []kapv1alpha1.ModelAccess{{Provider: "mock", Allow: []string{"mock-*"}}},
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", fallbackScript)}},
				}},
			},
		},
	} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}

	task := waitForPhase(t, startTask(t, ns, "spend", "spender", ""), kapv1alpha1.AgentTaskSucceeded)
	logs, err := podLogs(ctx, ns, task.Status.PodName, "agent")
	if err != nil {
		t.Fatal(err)
	}
	large, small := `"model":"mock-large"`, `"model":"mock-small"`
	if want := strings.Join([]string{large, large, large, small, small, small, "kap_budget_exhausted"}, " "); strings.TrimSpace(logs) != want {
		sidecar, _ := podLogs(ctx, ns, task.Status.PodName, "kap-sidecar")
		t.Fatalf("models = %s\nwant %s\nsidecar logs:\n%s", logs, want, sidecar)
	}

	eventually(t, "budget status to report the fallback", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(budget), budget); err != nil {
			return err
		}
		if !meta.IsStatusConditionTrue(budget.Status.Conditions, kapv1alpha1.ConditionFallbackActive) || !meta.IsStatusConditionTrue(budget.Status.Conditions, "Ready") {
			return fmt.Errorf("conditions = %+v", budget.Status.Conditions)
		}
		return nil
	})
	replaced := 0
	for _, step := range recordedSteps(t, ns, task.Status.RunID, 7) {
		if f := step.Fallback; f != nil && f.RequestedModel == "mock-large" && f.Budget == "team" && step.Model == "mock-small" {
			replaced++
		}
	}
	if replaced != 3 {
		t.Errorf("%d steps record the fallback, want 3", replaced)
	}
}

// TestBudget requires the server to be connected to a database.
func TestBudget(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	baseURL := deployMockLLM(t, ns)

	// Every mock completion uses 17 tokens, so a limit of 40 tokens admits
	// three calls: the third ends at 51 tokens, within the overshoot of one
	// call that leases allow.
	objs := []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mock-llm", Namespace: ns}, StringData: map[string]string{"api-key": providerKey}},
		&kapv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "mock", Namespace: ns},
			Spec: kapv1alpha1.ModelProviderSpec{
				Type: kapv1alpha1.ProviderTypeOpenAI, BaseURL: baseURL,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "mock-llm", Key: "api-key"},
				Models:         []kapv1alpha1.ModelDefinition{{Name: "mock-1"}},
			},
		},
		&kapv1alpha1.AgentBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "tight", Namespace: ns},
			Spec: kapv1alpha1.AgentBudgetSpec{
				Period: kapv1alpha1.BudgetPeriodDaily,
				Limit:  kapv1alpha1.BudgetLimit{Tokens: ptr.To[int64](40)},
			},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "spender", Namespace: ns},
			Spec: kapv1alpha1.AgentSpec{
				Mode:   kapv1alpha1.AgentModeTask,
				Models: []kapv1alpha1.ModelAccess{{Provider: "mock"}},
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", budgetScript)}},
				}},
			},
		},
		&kapv1alpha1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: "spend", Namespace: ns},
			Spec:       kapv1alpha1.AgentTaskSpec{Agent: "spender"},
		},
	}
	for _, obj := range objs {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}

	var pod corev1.Pod
	eventually(t, "task to finish", func(ctx context.Context) error {
		task := &kapv1alpha1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "spend"}, task); err != nil {
			return err
		}
		if task.Status.Phase != kapv1alpha1.AgentTaskSucceeded {
			return fmt.Errorf("phase = %q", task.Status.Phase)
		}
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelAgentTask: "spend"}); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("task pod not found")
		}
		pod = pods.Items[0]
		return nil
	})
	logs, err := podLogs(ctx, ns, pod.Name, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(logs); got != "200 200 200 429 429 429" {
		sidecar, _ := podLogs(ctx, ns, pod.Name, "kap-sidecar")
		t.Fatalf("status codes = %q\nsidecar logs:\n%s", got, sidecar)
	}

	eventually(t, "budget status to report exhaustion", func(ctx context.Context) error {
		b := &kapv1alpha1.AgentBudget{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "tight"}, b); err != nil {
			return err
		}
		cond := meta.FindStatusCondition(b.Status.Conditions, "Exhausted")
		if b.Status.Usage.Tokens != 51 || cond == nil || cond.Status != metav1.ConditionTrue || b.Status.MatchedAgents != 1 {
			return fmt.Errorf("status = %+v", b.Status)
		}
		return nil
	})
	eventually(t, "an exhaustion event", func(ctx context.Context) error {
		list := &eventsv1.EventList{}
		if err := c.List(ctx, list, client.InNamespace(ns)); err != nil {
			return err
		}
		for i := range list.Items {
			if e := &list.Items[i]; e.Reason == "BudgetExhausted" && e.Regarding.Name == "tight" {
				return nil
			}
		}
		return fmt.Errorf("no BudgetExhausted event among %d events", len(list.Items))
	})
}
