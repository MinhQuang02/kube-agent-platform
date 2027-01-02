package controller

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func TestRedactPatternValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	create := func(name string, patterns ...string) error {
		return k8sClient.Create(context.Background(), &kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: kapv1beta1.AgentSpec{
				Mode:          kapv1beta1.AgentModeService,
				Workload:      kapv1beta1.AgentWorkload{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}},
				Observability: &kapv1beta1.ObservabilitySpec{PayloadCapture: kapv1beta1.PayloadCaptureFull, RedactPatterns: patterns},
			},
		})
	}
	if err := create("valid", `(?i)\b[a-z0-9.]+@example\.com\b`, `\d{3}-\d{2}-\d{4}`); err != nil {
		t.Errorf("valid patterns were rejected: %v", err)
	}
	for name, pattern := range map[string]string{"syntax": "(", "lookahead": "(?=a)", "empty": "", "long": strings.Repeat("a", 257)} {
		if err := create(name, pattern); !apierrors.IsInvalid(err) {
			t.Errorf("pattern %q: error = %v, want Invalid", pattern, err)
		}
	}
}
