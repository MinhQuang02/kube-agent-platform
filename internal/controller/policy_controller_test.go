package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func TestAgentPolicyStatus(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	createAgent(t, ns, func(a *kapv1beta1.Agent) {
		a.Name = "prod-agent"
		a.Labels = map[string]string{"tier": "prod"}
	})
	createAgent(t, ns, func(a *kapv1beta1.Agent) { a.Name = "dev-agent" })

	p := &kapv1beta1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "guardrails", Namespace: ns},
		Spec: kapv1beta1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "prod"}},
			Rules: []kapv1beta1.PolicyRule{
				{Name: "no-delete", Action: kapv1beta1.RuleActionDeny, Match: kapv1beta1.RuleMatch{Tools: []string{"*/delete_*"}}},
				{Name: "broken", Action: kapv1beta1.RuleActionDeny, When: "run.steps >"},
			},
		},
	}
	if err := k8sClient.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	current := &kapv1beta1.AgentPolicy{}
	eventually(t, "invalid policy status", func() error {
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(p), current); err != nil {
			return err
		}
		status, reason := conditionStatus(current.Status.Conditions, kapv1beta1.ConditionReady)
		if status != metav1.ConditionFalse || reason != kapv1beta1.ReasonPolicyInvalid {
			return fmt.Errorf("ready = %s (%s)", status, reason)
		}
		if current.Status.MatchedAgents != 1 {
			return fmt.Errorf("matchedAgents = %d", current.Status.MatchedAgents)
		}
		return nil
	})
	if msg := readyCondition(current.Status.Conditions).Message; !strings.Contains(msg, "(broken)") {
		t.Errorf("condition message %q does not name the broken rule", msg)
	}

	current.Spec.Rules = current.Spec.Rules[:1]
	if err := k8sClient.Update(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	eventually(t, "valid policy status", func() error {
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(p), current); err != nil {
			return err
		}
		if status, _ := conditionStatus(current.Status.Conditions, kapv1beta1.ConditionReady); status != metav1.ConditionTrue {
			return fmt.Errorf("ready = %s", status)
		}
		return nil
	})
}

func readyCondition(conds []metav1.Condition) metav1.Condition {
	for _, c := range conds {
		if c.Type == kapv1beta1.ConditionReady {
			return c
		}
	}
	return metav1.Condition{}
}

func TestModelProviderCredentials(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	p := &kapv1beta1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "anthropic", Namespace: ns},
		Spec: kapv1beta1.ModelProviderSpec{
			Type:           kapv1beta1.ProviderTypeAnthropic,
			CredentialsRef: &kapv1beta1.SecretKeyReference{Name: "anthropic-key", Key: "api-key"},
		},
	}
	if err := k8sClient.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	waitForProviderReady := func(want metav1.ConditionStatus, wantReason string) {
		t.Helper()
		eventually(t, "provider condition", func() error {
			current := &kapv1beta1.ModelProvider{}
			if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(p), current); err != nil {
				return err
			}
			status, reason := conditionStatus(current.Status.Conditions, kapv1beta1.ConditionReady)
			if status != want || reason != wantReason {
				return fmt.Errorf("ready = %s (%s)", status, reason)
			}
			return nil
		})
	}
	waitForProviderReady(metav1.ConditionFalse, kapv1beta1.ReasonCredentialsMissing)

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "anthropic-key", Namespace: ns},
		Data:       map[string][]byte{"api-key": []byte("secret")},
	}
	if err := k8sClient.Create(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	// Secrets are not watched; touching the provider triggers a recheck.
	eventually(t, "touch provider", func() error {
		current := &kapv1beta1.ModelProvider{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(p), current); err != nil {
			return err
		}
		current.Spec.BaseURL = "https://api.anthropic.com"
		return k8sClient.Update(context.Background(), current)
	})
	waitForProviderReady(metav1.ConditionTrue, kapv1beta1.ReasonCredentialsFound)
}

func TestAgentBudgetFallback(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()
	budget := &kapv1beta1.AgentBudget{
		ObjectMeta: metav1.ObjectMeta{Name: "team", Namespace: ns},
		Spec: kapv1beta1.AgentBudgetSpec{
			Period: kapv1beta1.BudgetPeriodDaily, Limit: kapv1beta1.BudgetLimit{Cost: ptr.To(kapv1beta1.Money("10"))},
			ModelFallback: &kapv1beta1.ModelFallback{Models: []kapv1beta1.ModelReplacement{
				{Provider: "openai", Replace: []string{"gpt-5", "o*"}, With: "gpt-5-mini"},
			}},
		},
	}
	createAgent(t, ns, func(a *kapv1beta1.Agent) {
		a.Name, a.Spec.Models = "granted", []kapv1beta1.ModelAccess{{Provider: "openai", Allow: []string{"gpt-5*"}}}
	})
	createAgent(t, ns, func(a *kapv1beta1.Agent) {
		a.Name, a.Spec.Models = "unaffected", []kapv1beta1.ModelAccess{{Provider: "openai", Allow: []string{"gpt-4o"}}, {Provider: "other"}}
	})
	lacking := createAgent(t, ns, func(a *kapv1beta1.Agent) {
		a.Name, a.Spec.Models = "lacking", []kapv1beta1.ModelAccess{{Provider: "openai", Allow: []string{"gpt-5"}}}
	})
	if err := k8sClient.Create(ctx, budget); err != nil {
		t.Fatal(err)
	}
	if budget.Spec.ModelFallback.AtPercent != 80 {
		t.Errorf("default threshold = %d", budget.Spec.ModelFallback.AtPercent)
	}
	waitFor := func(status metav1.ConditionStatus, message string) {
		t.Helper()
		eventually(t, "budget condition: "+message, func() error {
			current := &kapv1beta1.AgentBudget{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(budget), current); err != nil {
				return err
			}
			if c := readyCondition(current.Status.Conditions); c.Status != status || !strings.Contains(c.Message, message) {
				return fmt.Errorf("ready = %s: %s", c.Status, c.Message)
			}
			return nil
		})
	}
	waitFor(metav1.ConditionFalse, `model provider "openai" not found`)

	provider := &kapv1beta1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: ns},
		Spec:       kapv1beta1.ModelProviderSpec{Type: kapv1beta1.ProviderTypeOpenAI, Models: []kapv1beta1.ModelDefinition{{Name: "gpt-5-mini"}}},
	}
	if err := k8sClient.Create(ctx, provider); err != nil {
		t.Fatal(err)
	}
	waitFor(metav1.ConditionFalse, `has no pricing in model provider "openai"`)

	eventually(t, "pricing", func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(provider), provider); err != nil {
			return err
		}
		provider.Spec.Models[0].Pricing = &kapv1beta1.ModelPricing{InputPerMillionTokens: "0.25", OutputPerMillionTokens: "2"}
		return k8sClient.Update(ctx, provider)
	})
	waitFor(metav1.ConditionFalse, "is not granted to: lacking")

	updateAgent(t, lacking, func(a *kapv1beta1.Agent) { a.Spec.Models[0].Allow = append(a.Spec.Models[0].Allow, "gpt-5-mini") })
	waitFor(metav1.ConditionTrue, "")
}
