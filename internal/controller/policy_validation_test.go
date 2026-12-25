package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func TestApprovalRuleValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()
	n := 0
	create := func(rule kapv1alpha1.PolicyRule) error {
		n++
		return k8sClient.Create(ctx, &kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("p%d", n), Namespace: ns},
			Spec:       kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{rule}},
		})
	}
	hold := func(match kapv1alpha1.RuleMatch, settings *kapv1alpha1.ApprovalSettings) kapv1alpha1.PolicyRule {
		return kapv1alpha1.PolicyRule{Name: "hold", Action: kapv1alpha1.RuleActionRequireApproval, Match: match, Approval: settings}
	}
	tools := kapv1alpha1.RuleMatch{Tools: []string{"payments/refund"}}
	timeout := func(d time.Duration) *kapv1alpha1.ApprovalSettings {
		return &kapv1alpha1.ApprovalSettings{Timeout: &metav1.Duration{Duration: d}}
	}

	for name, rule := range map[string]kapv1alpha1.PolicyRule{
		"tool patterns": hold(tools, nil),
		"tool calls":    hold(kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationToolCall}}, nil),
		"settings": hold(tools, &kapv1alpha1.ApprovalSettings{
			Timeout:   &metav1.Duration{Duration: 4 * time.Hour},
			Reviewers: []kapv1alpha1.Reviewer{{Kind: kapv1alpha1.ReviewerKindGroup, Name: "finance"}},
		}),
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if err := create(rule); err != nil {
				t.Errorf("Create() error = %v", err)
			}
		})
	}
	for name, rule := range map[string]kapv1alpha1.PolicyRule{
		"no match":         hold(kapv1alpha1.RuleMatch{}, nil),
		"model operations": hold(kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationModelCall}}, nil),
		"host patterns":    hold(kapv1alpha1.RuleMatch{Hosts: []string{"example.com"}}, nil),
		"short timeout":    hold(tools, timeout(5*time.Second)),
		"long timeout":     hold(tools, timeout(25*time.Hour)),
		"unknown reviewer kind": hold(tools, &kapv1alpha1.ApprovalSettings{
			Reviewers: []kapv1alpha1.Reviewer{{Kind: "ServiceAccount", Name: "bot"}},
		}),
		"approval on a deny rule": {Name: "deny", Action: kapv1alpha1.RuleActionDeny, Match: tools,
			Approval: &kapv1alpha1.ApprovalSettings{}},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			if err := create(rule); !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want Invalid", err)
			}
		})
	}
}
