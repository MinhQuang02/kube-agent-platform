//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/server"
)

// TestApprovals checks that RequireApproval rules hold tool calls until a
// reviewer decides them through the records API, and that calls nobody
// decides expire.
func TestApprovals(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	// Reviewers are notified through a webhook of the mock server.
	hooks := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hooks", Namespace: ns},
		StringData: map[string]string{"url": fmt.Sprintf("http://mockllm.%s.svc:8080/webhook", ns), "signing-key": webhookKey},
	}
	if err := c.Create(ctx, hooks); err != nil {
		t.Fatal(err)
	}
	url := kapv1alpha1.SecretKeyReference{Name: "hooks", Key: "url"}
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "issues", Namespace: ns},
		Spec: kapv1alpha1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"approvals": "on"}},
			Rules: []kapv1alpha1.PolicyRule{{
				Name: "review-issues", Action: kapv1alpha1.RuleActionRequireApproval,
				Match:   kapv1alpha1.RuleMatch{Tools: []string{"mock-tools/create_issue"}},
				When:    `request.tool.arguments.project != "QA"`,
				Message: "Issues outside QA need a reviewer.",
				Approval: &kapv1alpha1.ApprovalSettings{
					Timeout: &metav1.Duration{Duration: 2 * time.Minute},
					Webhooks: []kapv1alpha1.ApprovalWebhook{{
						URLSecretRef:        url,
						SigningKeySecretRef: &kapv1alpha1.SecretKeyReference{Name: "hooks", Key: "signing-key"},
						IncludeArguments:    true,
					}},
				},
			}, {
				Name: "review-qa", Action: kapv1alpha1.RuleActionRequireApproval,
				Match: kapv1alpha1.RuleMatch{Tools: []string{"mock-tools/create_issue"}},
				When:  `request.tool.arguments.project == "QA"`,
				Approval: &kapv1alpha1.ApprovalSettings{
					Timeout:  &metav1.Duration{Duration: 10 * time.Second},
					Webhooks: []kapv1alpha1.ApprovalWebhook{{URLSecretRef: url}},
				},
			}},
		},
	}
	if err := c.Create(ctx, p); err != nil {
		t.Fatal(err)
	}

	// A reviewer approves the issue in OPS, denies the one in HR and leaves
	// the one in QA to expire.
	reviewCtx, stopReview := context.WithCancel(ctx)
	reviewed := make(chan error, 1)
	go func() { reviewed <- review(reviewCtx, ns) }()

	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "reviewed", Labels: map[string]string{"approvals": "on"}},
		Spec: kapv1alpha1.AgentSpec{
			Tools: []kapv1alpha1.ToolAccess{{Server: "mock-tools", Allow: []string{"create_issue", "echo"}}},
		},
	}
	_, results, logs := runTask(t, ns, agent, `
tool echo appr echo '{"text":"not held"}'
tool approved appr create_issue '{"project":"OPS"}'
tool denied appr create_issue '{"project":"HR"}'
tool denied-again appr create_issue '{"project":"HR"}'
tool expired appr create_issue '{"project":"QA"}'
`)
	stopReview()
	if err := <-reviewed; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	// Held calls get an event stream, so the outcome is in the tool result.
	// The retry of the denied call is answered at once, with the error code.
	want := map[string]callResult{
		"echo":         {status: 200, code: "none"},
		"approved":     {status: 200, code: "none"},
		"denied":       {status: 200, code: "none", isError: true},
		"denied-again": {status: 200, code: "kap_not_approved", isError: true},
		"expired":      {status: 200, code: "none", isError: true},
	}
	for label, w := range want {
		got, ok := results[label]
		if !ok || got.status != w.status || got.code != w.code || got.isError != w.isError {
			t.Errorf("%s = %+v, want %+v\n%s", label, got, w, logs)
		}
	}

	// The approval of each held call is recorded in its step.
	steps := recordedSteps(t, ns, "appr", 5)
	held := func(state string, allowed bool) func(*event.Step) bool {
		return func(s *event.Step) bool {
			return s.Kind == event.KindToolCall && s.Approval != nil && s.Approval.State == state && s.Decision.Allowed == allowed
		}
	}
	if s := findStep(t, steps, "the call not held", func(s *event.Step) bool { return s.Tool == "echo" }); s.Approval != nil || !s.Decision.Allowed {
		t.Errorf("call not held = %+v", s)
	}
	if s := findStep(t, steps, "the approved call", held("Approved", true)); s.Approval.Reviewer == "" || s.Approval.Reason != "checked by e2e" {
		t.Errorf("approved call approval = %+v", s.Approval)
	}
	denied := 0
	for i := range steps {
		s := &steps[i]
		if !held("Denied", false)(s) {
			continue
		}
		denied++
		if s.Decision.Source != policy.SourceApproval || s.Decision.Rule != "review-issues" ||
			!strings.Contains(s.Decision.Reason, "HR issues are filed by people") {
			t.Errorf("denied call decision = %+v", s.Decision)
		}
	}
	if denied != 2 {
		t.Errorf("%d denied calls recorded, want 2: the retry is answered by the same denial", denied)
	}
	if s := findStep(t, steps, "the expired call", held("Expired", false)); s.Decision.Rule != "review-qa" {
		t.Errorf("expired call decision = %+v", s.Decision)
	}

	// The approvals keep their decisions: the retry joined the denial, and
	// the approved call was executed once.
	list := approvals(t, ns, "")
	states := map[recordsv1alpha1.ApprovalState]int{}
	for _, a := range list.Items {
		states[a.Status.State]++
		if a.Status.State == recordsv1alpha1.ApprovalApproved && a.Status.UsedAt == nil {
			t.Errorf("approved approval %s was not used", a.Name)
		}
		if a.Spec.Agent != "reviewed" || a.Spec.Run != "appr" || len(a.Spec.Rules) != 1 {
			t.Errorf("approval spec = %+v", a.Spec)
		}
	}
	if len(list.Items) != 3 || states[recordsv1alpha1.ApprovalApproved] != 1 ||
		states[recordsv1alpha1.ApprovalDenied] != 1 || states[recordsv1alpha1.ApprovalExpired] != 1 {
		t.Errorf("approvals by state = %v", states)
	}

	verifyNotifications(t, ns)

	// Requests are announced on the Agent for reviewers.
	eventually(t, "an ApprovalRequested event", func(ctx context.Context) error {
		events, err := clientset.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
			FieldSelector: "involvedObject.kind=Agent,involvedObject.name=reviewed,reason=ApprovalRequested",
		})
		if err != nil {
			return err
		}
		if len(events.Items) == 0 {
			return fmt.Errorf("no events")
		}
		return nil
	})
}

// webhookKey signs the notifications of approvals in the tests.
const webhookKey = "e2e-signing-key"

// receivedWebhook is a notification that the mock server received.
type receivedWebhook struct {
	ID        string                      `json:"id"`
	Timestamp string                      `json:"timestamp"`
	Signature string                      `json:"signature"`
	Body      json.RawMessage             `json:"body"`
	Notice    server.ApprovalNotification `json:"-"`
}

// verifyNotifications checks the notifications of TestApprovals that the
// mock server of a namespace received: a request and an outcome of each of
// the three approvals, signed by the rule that signs them, with arguments
// for the rule that includes them.
func verifyNotifications(t *testing.T, ns string) {
	t.Helper()
	var got map[string]*receivedWebhook
	eventually(t, "the notifications of the approvals", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{"app": "mockllm"}); err != nil {
			return err
		}
		got = map[string]*receivedWebhook{}
		types := map[string]int{}
		for i := range pods.Items {
			logs, err := podLogs(ctx, ns, pods.Items[i].Name, "")
			if err != nil {
				return err
			}
			for _, line := range strings.Split(logs, "\n") {
				raw, ok := strings.CutPrefix(line, "WEBHOOK ")
				if !ok {
					continue
				}
				w := &receivedWebhook{}
				if err := json.Unmarshal([]byte(raw), w); err != nil {
					return err
				}
				if err := json.Unmarshal(w.Body, &w.Notice); err != nil {
					return err
				}
				if _, dup := got[w.ID]; !dup {
					types[w.Notice.Type]++
				}
				got[w.ID] = w
			}
		}
		if types["ApprovalRequested"] != 3 || types["ApprovalApproved"] != 1 || types["ApprovalDenied"] != 1 || types["ApprovalExpired"] != 1 {
			return fmt.Errorf("received notifications by type %v", types)
		}
		return nil
	})
	for id, w := range got {
		var args struct{ Project string }
		_ = json.Unmarshal(w.Notice.Approval.Spec.Arguments, &args)
		rule := w.Notice.Approval.Spec.Rules[0].Rule
		switch {
		case w.ID != w.Notice.ID || w.Notice.Approval.Spec.Agent != "reviewed" || !strings.Contains(w.Notice.Text, "create_issue"):
			t.Errorf("notification %s = %+v", id, w.Notice)
		case rule == "review-issues" && (w.Signature != "v1="+server.WebhookSignature([]byte(webhookKey), w.Timestamp, w.Body) || args.Project == ""):
			t.Errorf("notification %s of the signing rule: signature %q, arguments %s", id, w.Signature, w.Notice.Approval.Spec.Arguments)
		case rule == "review-qa" && (w.Signature != "" || w.Notice.Approval.Spec.Arguments != nil):
			t.Errorf("notification %s of the rule without key and arguments: signature %q, arguments %s", id, w.Signature, w.Notice.Approval.Spec.Arguments)
		}
	}
}

// approvals lists the approvals of a namespace, in a state or all.
func approvals(t *testing.T, ns string, state recordsv1alpha1.ApprovalState) *recordsv1alpha1.ApprovalList {
	t.Helper()
	list, err := listApprovals(context.Background(), ns, state)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func listApprovals(ctx context.Context, ns string, state recordsv1alpha1.ApprovalState) (*recordsv1alpha1.ApprovalList, error) {
	req := clientset.Discovery().RESTClient().Get().AbsPath("/apis/records.kap.dev/v1alpha1/namespaces/" + ns + "/approvals")
	if state != "" {
		req = req.Param("fieldSelector", "status.state="+string(state))
	}
	raw, err := req.DoRaw(ctx)
	if err != nil {
		return nil, err
	}
	list := &recordsv1alpha1.ApprovalList{}
	return list, json.Unmarshal(raw, list)
}

// review decides the pending approvals of a namespace by the project of the
// issue until the context ends, and returns the context's error then.
func review(ctx context.Context, ns string) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		list, err := listApprovals(ctx, ns, recordsv1alpha1.ApprovalPending)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		for i := range list.Items {
			a := &list.Items[i]
			var args struct{ Project string }
			if err := json.Unmarshal(a.Spec.Arguments, &args); err != nil {
				return fmt.Errorf("arguments of approval %s: %w", a.Name, err)
			}
			var decision recordsv1alpha1.ApprovalStatus
			switch args.Project {
			case "OPS":
				decision = recordsv1alpha1.ApprovalStatus{State: recordsv1alpha1.ApprovalApproved, Reason: "checked by e2e"}
			case "HR":
				decision = recordsv1alpha1.ApprovalStatus{State: recordsv1alpha1.ApprovalDenied, Reason: "HR issues are filed by people"}
			default:
				continue
			}
			body, err := json.Marshal(&recordsv1alpha1.Approval{
				TypeMeta:   metav1.TypeMeta{APIVersion: "records.kap.dev/v1alpha1", Kind: "Approval"},
				ObjectMeta: metav1.ObjectMeta{Name: a.Name, Namespace: ns},
				Status:     decision,
			})
			if err != nil {
				return err
			}
			_, err = clientset.Discovery().RESTClient().Put().
				AbsPath("/apis/records.kap.dev/v1alpha1/namespaces/"+ns+"/approvals/"+a.Name+"/approval").
				SetHeader("Content-Type", "application/json").Body(body).DoRaw(ctx)
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("deciding approval %s: %w", a.Name, err)
			}
		}
	}
}
