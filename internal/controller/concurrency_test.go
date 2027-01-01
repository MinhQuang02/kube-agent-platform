package controller

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func TestConcurrencyValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	wait := func(d time.Duration) *metav1.Duration { return &metav1.Duration{Duration: d} }
	for name, tt := range map[string]struct {
		mode  kapv1beta1.AgentMode
		spec  kapv1beta1.ConcurrencySpec
		valid bool
	}{
		"default-wait":  {kapv1beta1.AgentModeService, kapv1beta1.ConcurrencySpec{MaxRunsPerPod: 1}, true},
		"no-wait":       {kapv1beta1.AgentModeService, kapv1beta1.ConcurrencySpec{MaxRunsPerPod: 4, MaxWait: wait(0)}, true},
		"long-wait":     {kapv1beta1.AgentModeService, kapv1beta1.ConcurrencySpec{MaxRunsPerPod: 4, MaxWait: wait(2 * time.Hour)}, false},
		"negative-wait": {kapv1beta1.AgentModeService, kapv1beta1.ConcurrencySpec{MaxRunsPerPod: 4, MaxWait: wait(-time.Second)}, false},
		"no-runs":       {kapv1beta1.AgentModeService, kapv1beta1.ConcurrencySpec{}, false},
		"task":          {kapv1beta1.AgentModeTask, kapv1beta1.ConcurrencySpec{MaxRunsPerPod: 1}, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := managedAgent(tt.mode)
			a.Name, a.Namespace, a.Spec.Concurrency = name, ns, &tt.spec
			err := k8sClient.Create(context.Background(), a)
			if tt.valid && err != nil || !tt.valid && !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want valid = %v", err, tt.valid)
			}
		})
	}
}
