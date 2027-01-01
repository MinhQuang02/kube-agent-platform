package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func TestApprovalRuleValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()
	n := 0
	create := func(rule kapv1beta1.PolicyRule) error {
		n++
		return k8sClient.Create(ctx, &kapv1beta1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("p%d", n), Namespace: ns},
			Spec:       kapv1beta1.AgentPolicySpec{Rules: []kapv1beta1.PolicyRule{rule}},
		})
	}
	hold := func(match kapv1beta1.RuleMatch, settings *kapv1beta1.ApprovalSettings) kapv1beta1.PolicyRule {
		return kapv1beta1.PolicyRule{Name: "hold", Action: kapv1beta1.RuleActionRequireApproval, Match: match, Approval: settings}
	}
	tools := kapv1beta1.RuleMatch{Tools: []string{"payments/refund"}}
	timeout := func(d time.Duration) *kapv1beta1.ApprovalSettings {
		return &kapv1beta1.ApprovalSettings{Timeout: &metav1.Duration{Duration: d}}
	}

	for name, rule := range map[string]kapv1beta1.PolicyRule{
		"tool patterns": hold(tools, nil),
		"tool calls":    hold(kapv1beta1.RuleMatch{Operations: []kapv1beta1.Operation{kapv1beta1.OperationToolCall}}, nil),
		"settings": hold(tools, &kapv1beta1.ApprovalSettings{
			Timeout:   &metav1.Duration{Duration: 4 * time.Hour},
			Reviewers: []kapv1beta1.Reviewer{{Kind: kapv1beta1.ReviewerKindGroup, Name: "finance"}},
		}),
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if err := create(rule); err != nil {
				t.Errorf("Create() error = %v", err)
			}
		})
	}
	for name, rule := range map[string]kapv1beta1.PolicyRule{
		"no match":         hold(kapv1beta1.RuleMatch{}, nil),
		"model operations": hold(kapv1beta1.RuleMatch{Operations: []kapv1beta1.Operation{kapv1beta1.OperationModelCall}}, nil),
		"host patterns":    hold(kapv1beta1.RuleMatch{Hosts: []string{"example.com"}}, nil),
		"short timeout":    hold(tools, timeout(5*time.Second)),
		"long timeout":     hold(tools, timeout(25*time.Hour)),
		"unknown reviewer kind": hold(tools, &kapv1beta1.ApprovalSettings{
			Reviewers: []kapv1beta1.Reviewer{{Kind: "ServiceAccount", Name: "bot"}},
		}),
		"approval on a deny rule": {Name: "deny", Action: kapv1beta1.RuleActionDeny, Match: tools,
			Approval: &kapv1beta1.ApprovalSettings{}},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			if err := create(rule); !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want Invalid", err)
			}
		})
	}
}
