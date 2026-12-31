package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// fakeReviews answers TokenReviews from a table of tokens.
type fakeReviews struct {
	statuses map[string]authenticationv1.TokenReviewStatus
	calls    atomic.Int32
	err      error
}

func (f *fakeReviews) Create(_ context.Context, r *authenticationv1.TokenReview, _ metav1.CreateOptions) (*authenticationv1.TokenReview, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	out := r.DeepCopy()
	out.Status = f.statuses[r.Spec.Token]
	return out, nil
}

func boundStatus(namespace, sa, pod, uid string) authenticationv1.TokenReviewStatus {
	return authenticationv1.TokenReviewStatus{
		Authenticated: true,
		Audiences:     []string{"kap-server"},
		User: authenticationv1.UserInfo{
			Username: "system:serviceaccount:" + namespace + ":" + sa,
			Extra: map[string]authenticationv1.ExtraValue{
				extraPodName: {pod},
				extraPodUID:  {uid},
			},
		},
	}
}

func TestTokenReviewAuthenticator(t *testing.T) {
	unbound := boundStatus("team-a", "sa", "p", "u")
	unbound.User.Extra = nil
	wrongAudience := boundStatus("team-a", "sa", "p", "u")
	wrongAudience.Audiences = []string{"https://kubernetes.default.svc"}
	user := boundStatus("team-a", "sa", "p", "u")
	user.User.Username = "alice"
	reviews := &fakeReviews{statuses: map[string]authenticationv1.TokenReviewStatus{
		"good":           boundStatus("team-a", "kap-agent-triage", "triage-abc", "uid-1"),
		"unbound":        unbound,
		"wrong-audience": wrongAudience,
		"user":           user,
		"rejected":       {Authenticated: false, Error: "token expired"},
	}}
	now := time.Now()
	a := &TokenReviewAuthenticator{Reviews: reviews, Audience: "kap-server", TTL: time.Minute, now: func() time.Time { return now }}
	ctx := context.Background()

	c, err := a.Authenticate(ctx, "good")
	if err != nil {
		t.Fatal(err)
	}
	if *c != (Caller{Namespace: "team-a", ServiceAccount: "kap-agent-triage", PodName: "triage-abc", PodUID: "uid-1"}) {
		t.Errorf("caller = %+v", c)
	}
	if _, err := a.Authenticate(ctx, "good"); err != nil || reviews.calls.Load() != 1 {
		t.Errorf("cached token reviewed again: %d calls, %v", reviews.calls.Load(), err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := a.Authenticate(ctx, "good"); err != nil || reviews.calls.Load() != 2 {
		t.Errorf("expired cache entry not reviewed again: %d calls", reviews.calls.Load())
	}

	for _, token := range []string{"", "unbound", "wrong-audience", "user", "rejected", "unknown"} {
		if _, err := a.Authenticate(ctx, token); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("token %q: err = %v", token, err)
		}
	}

	failing := &TokenReviewAuthenticator{Reviews: &fakeReviews{err: errors.New("api unavailable")}, Audience: "kap-server"}
	if _, err := failing.Authenticate(ctx, "good"); err == nil || errors.Is(err, ErrUnauthenticated) {
		t.Errorf("API failure reported as %v", err)
	}
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := kapv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func objects() []client.Object {
	return []client.Object{
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", Labels: map[string]string{"tier": "prod"}, Generation: 3,
				Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}"}},
			Spec: kapv1alpha1.AgentSpec{
				Mode:     kapv1alpha1.AgentModeService,
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{}},
				Models:   []kapv1alpha1.ModelAccess{{Provider: "openai"}, {Provider: "missing"}},
				Tools:    []kapv1alpha1.ToolAccess{{Server: "tickets"}},
			},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "prod", Namespace: "team-a"},
			Spec:       kapv1alpha1.AgentPolicySpec{AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "prod"}}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "dev", Namespace: "team-a"},
			Spec:       kapv1alpha1.AgentPolicySpec{AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "dev"}}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "other-namespace", Namespace: "team-b"},
		},
		&kapv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: "team-a"},
			Spec: kapv1alpha1.ModelProviderSpec{
				Type:           kapv1alpha1.ProviderTypeOpenAI,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "llm", Key: "openai"},
			},
		},
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "tickets", Namespace: "team-a"},
			Spec: kapv1alpha1.ToolServerSpec{
				URL:            "http://tickets:8080/mcp",
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "tools", Key: "missing-key"},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "llm", Namespace: "team-a"},
			Data:       map[string][]byte{"openai": []byte("sk-1"), "other": []byte("unrelated")},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "triage-abc", Namespace: "team-a", UID: "uid-1", Labels: map[string]string{kapv1alpha1.LabelAgent: "triage"}},
			Spec:       corev1.PodSpec{ServiceAccountName: "kap-agent-triage"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "impostor", Namespace: "team-a", UID: "uid-2", Labels: map[string]string{kapv1alpha1.LabelAgent: "triage"}},
			Spec:       corev1.PodSpec{ServiceAccountName: "default"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: "team-a", UID: "uid-3"},
			Spec:       corev1.PodSpec{ServiceAccountName: "default"},
		},
	}
}

func TestBundleBuilder(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()
	b := &BundleBuilder{Reader: c, Secrets: c}
	ctx := context.Background()

	bundle, err := b.Build(ctx, "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Agent.Name != "triage" || bundle.Agent.Generation != 3 || bundle.Agent.Annotations != nil {
		t.Errorf("agent metadata = %+v", bundle.Agent.ObjectMeta)
	}
	if len(bundle.Policies) != 1 || bundle.Policies[0].Name != "prod" {
		t.Errorf("policies = %+v", bundle.Policies)
	}
	if len(bundle.Providers) != 1 || len(bundle.ToolServers) != 1 {
		t.Errorf("providers = %d, tool servers = %d", len(bundle.Providers), len(bundle.ToolServers))
	}
	if len(bundle.Credentials) != 1 || bundle.Credentials["llm/openai"] != "sk-1" {
		t.Errorf("credentials = %v", bundle.Credentials)
	}
	if len(bundle.Version) != 16 {
		t.Errorf("version = %q", bundle.Version)
	}

	again, _ := b.Build(ctx, "team-a", "triage", "")
	if again.Version != bundle.Version {
		t.Error("version changed without a change")
	}

	// The version changes with the configuration.
	agent := &kapv1alpha1.Agent{}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	agent.Spec.Suspend = true
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	changed, _ := b.Build(ctx, "team-a", "triage", "")
	if changed.Version == bundle.Version {
		t.Error("version did not change with the agent")
	}

	// Stop annotations become stopped runs.
	_ = c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	agent.Annotations[kapv1alpha1.AnnotationStopRunPrefix+"run-1"] = "runaway refunds"
	agent.Annotations[kapv1alpha1.AnnotationStopRunPrefix+"run-2"] = ""
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	stopped, _ := b.Build(ctx, "team-a", "triage", "")
	if len(stopped.StoppedRuns) != 2 || stopped.StoppedRuns["run-1"] != "runaway refunds" || stopped.StoppedRuns["run-2"] == "" {
		t.Errorf("stopped runs = %v", stopped.StoppedRuns)
	}
	if stopped.Agent.Annotations != nil {
		t.Error("annotations were copied into the bundle")
	}

	if _, err := b.Build(ctx, "team-a", "absent", ""); err == nil {
		t.Error("bundle built for an absent agent")
	}
}

func TestBundleBuilderCachesSecrets(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()
	now := time.Now()
	b := &BundleBuilder{Reader: c, Secrets: c, SecretTTL: time.Minute, now: func() time.Time { return now }}
	ctx := context.Background()
	if _, err := b.Build(ctx, "team-a", "triage", ""); err != nil {
		t.Fatal(err)
	}

	secret := &corev1.Secret{}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "llm"}, secret)
	secret.Data["openai"] = []byte("sk-2")
	_ = c.Update(ctx, secret)

	cached, _ := b.Build(ctx, "team-a", "triage", "")
	if cached.Credentials["llm/openai"] != "sk-1" {
		t.Error("secret was read again within its cache period")
	}
	now = now.Add(2 * time.Minute)
	rotated, _ := b.Build(ctx, "team-a", "triage", "")
	if rotated.Credentials["llm/openai"] != "sk-2" || rotated.Version == cached.Version {
		t.Errorf("rotated credential not picked up: %v", rotated.Credentials)
	}
}

type staticAuth map[string]*Caller

func (s staticAuth) Authenticate(_ context.Context, token string) (*Caller, error) {
	if c, ok := s[token]; ok {
		return c, nil
	}
	return nil, ErrUnauthenticated
}

func newHandler(t *testing.T) (*ConfigHandler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()
	h := &ConfigHandler{
		Auth: staticAuth{
			"agent":    {Namespace: "team-a", ServiceAccount: "kap-agent-triage", PodName: "triage-abc", PodUID: "uid-1"},
			"replaced": {Namespace: "team-a", ServiceAccount: "kap-agent-triage", PodName: "triage-abc", PodUID: "old-uid"},
			"impostor": {Namespace: "team-a", ServiceAccount: "default", PodName: "impostor", PodUID: "uid-2"},
			"plain":    {Namespace: "team-a", ServiceAccount: "default", PodName: "plain", PodUID: "uid-3"},
			"other-sa": {Namespace: "team-a", ServiceAccount: "default", PodName: "triage-abc", PodUID: "uid-1"},
			"gone":     {Namespace: "team-a", ServiceAccount: "default", PodName: "gone", PodUID: "uid-9"},
		},
		Builder:  &BundleBuilder{Reader: c, Secrets: c},
		Notifier: &Notifier{},
		Pods:     &PodVerifier{Reader: c},
		MaxWait:  2 * time.Second,
	}
	return h, c
}

func get(h http.Handler, token, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, ConfigPath+query, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestConfigHandlerAuthorization(t *testing.T) {
	h, _ := newHandler(t)
	tests := []struct {
		token  string
		status int
	}{
		{"agent", http.StatusOK},
		{"", http.StatusUnauthorized},
		{"unknown", http.StatusUnauthorized},
		{"replaced", http.StatusForbidden},
		{"impostor", http.StatusForbidden},
		{"plain", http.StatusForbidden},
		{"other-sa", http.StatusForbidden},
		{"gone", http.StatusForbidden},
	}
	for _, tt := range tests {
		if w := get(h, tt.token, ""); w.Code != tt.status {
			t.Errorf("token %q: status = %d %s", tt.token, w.Code, w.Body)
		}
	}
	if w := get(h, "agent", "?wait=forever"); w.Code != http.StatusBadRequest {
		t.Errorf("invalid wait: status = %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodPost, ConfigPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status = %d", w.Code)
	}
}

func TestConfigHandlerLongPoll(t *testing.T) {
	h, c := newHandler(t)
	w := get(h, "agent", "")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d", w.Code)
	}
	var b config.Bundle
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Credentials["llm/openai"] != "sk-1" {
		t.Fatalf("bundle = %+v, %v", b, err)
	}

	// Without changes the request waits and then reports no modification.
	start := time.Now()
	if w := get(h, "agent", "?version="+b.Version+"&wait=100ms"); w.Code != http.StatusNotModified {
		t.Errorf("status = %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Errorf("returned after %s", elapsed)
	}

	// A change wakes up the waiting request.
	result := make(chan *httptest.ResponseRecorder)
	go func() { result <- get(h, "agent", "?version="+b.Version+"&wait=1m") }()
	time.Sleep(50 * time.Millisecond)
	h.Notifier.Notify() // a notification without a change keeps it waiting
	time.Sleep(50 * time.Millisecond)
	agent := &kapv1alpha1.Agent{}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	agent.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{Reason: "incident"}
	_ = c.Update(context.Background(), agent)
	h.Notifier.Notify()
	select {
	case w := <-result:
		var updated config.Bundle
		_ = json.Unmarshal(w.Body.Bytes(), &updated)
		if w.Code != http.StatusOK || updated.Agent.Spec.Quarantine == nil || updated.Version == b.Version {
			t.Errorf("update = %d %+v", w.Code, updated.Agent.Spec.Quarantine)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting request did not return after a change")
	}

	// The requested wait is capped.
	start = time.Now()
	get(h, "agent", "?version="+b.Version+"x&wait=1h")
	if time.Since(start) > time.Second {
		t.Error("changed version did not return immediately")
	}

	// A deleted agent is reported as missing.
	_ = c.Delete(context.Background(), agent)
	if w := get(h, "agent", ""); w.Code != http.StatusNotFound {
		t.Errorf("deleted agent: status = %d", w.Code)
	}
}

// Sidecars of earlier versions ignore the RequireApproval action and would
// allow the calls it holds.
func TestConfigHandlerDeniesApprovalsForOldSidecars(t *testing.T) {
	h, c := newHandler(t)
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "approvals", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
			{Name: "note", Action: kapv1alpha1.RuleActionAudit},
			{Name: "close", Action: kapv1alpha1.RuleActionRequireApproval, Match: kapv1alpha1.RuleMatch{Tools: []string{"tickets/close"}},
				Message: "Closing tickets needs a review.", Approval: &kapv1alpha1.ApprovalSettings{}},
		}},
	}
	if err := c.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	version := ""
	rules := func(query string) []kapv1alpha1.PolicyRule {
		t.Helper()
		var b config.Bundle
		if err := json.Unmarshal(get(h, "agent", query).Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		version = b.Version
		for i := range b.Policies {
			if b.Policies[i].Name == "approvals" {
				return b.Policies[i].Spec.Rules
			}
		}
		t.Fatal("the policy is not in the bundle")
		return nil
	}

	for _, query := range []string{"", "?features=other"} {
		got := rules(query)
		if got[0].Action != kapv1alpha1.RuleActionAudit || got[1].Action != kapv1alpha1.RuleActionDeny || got[1].Approval != nil ||
			!strings.HasPrefix(got[1].Message, "Closing tickets needs a review. The call requires approval") {
			t.Errorf("rules for a sidecar with query %q = %+v", query, got)
		}
	}
	if got := rules("?features=other," + config.FeatureApprovals); got[1].Action != kapv1alpha1.RuleActionRequireApproval ||
		got[1].Approval == nil || got[1].Message != "Closing tickets needs a review." {
		t.Errorf("rules for a current sidecar = %+v", got[1])
	}

	// An old sidecar that received the unchanged rules from an old server
	// during an upgrade gets the replaced ones, once.
	if got := rules("?version=" + version); got[1].Action != kapv1alpha1.RuleActionDeny {
		t.Errorf("rules for a sidecar with the original version = %+v", got[1])
	}
	if w := get(h, "agent", "?version="+version); w.Code != http.StatusNotModified {
		t.Errorf("status for the version of the replaced rules = %d", w.Code)
	}
}

func TestNotifier(t *testing.T) {
	var n Notifier
	ch := n.Changed()
	select {
	case <-ch:
		t.Fatal("closed before a change")
	default:
	}
	n.Notify()
	select {
	case <-ch:
	default:
		t.Fatal("not closed after a change")
	}
	if n.Changed() == ch {
		t.Error("channel not replaced")
	}
}

func TestBearerPrefix(t *testing.T) {
	h, _ := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, ConfigPath, nil)
	req.Header.Set("Authorization", "Basic agent")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "unauthenticated") {
		t.Errorf("non-bearer authorization: %d %s", w.Code, w.Body)
	}
}

func TestBundleListsAdmittingAgents(t *testing.T) {
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	agent.Spec.Agents = []kapv1alpha1.AgentAccess{
		{Agent: "local"}, {Agent: "remote", Namespace: "team-x"}, {Agent: "closed", Namespace: "team-x"}, {Agent: "silent"}, {Agent: "missing"},
	}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct {
		namespace, name string
		a2a             *kapv1alpha1.A2ASpec
	}{
		{"team-a", "local", &kapv1alpha1.A2ASpec{URL: "http://local"}},
		{"team-x", "remote", &kapv1alpha1.A2ASpec{URL: "http://remote", Callers: []kapv1alpha1.A2ACaller{{Namespace: "team-a", Agent: "triage"}}}},
		{"team-x", "closed", &kapv1alpha1.A2ASpec{URL: "http://closed"}},
		{"team-a", "silent", nil},
	} {
		if err := c.Create(ctx, &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: a.name, Namespace: a.namespace}, Spec: kapv1alpha1.AgentSpec{A2A: a.a2a}}); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := (&BundleBuilder{Reader: c, Secrets: c}).Build(ctx, "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []config.PeerRef{{Namespace: "team-a", Name: "local", URL: "http://local"}, {Namespace: "team-x", Name: "remote", URL: "http://remote"}}
	if !slices.Equal(bundle.Peers, want) {
		t.Errorf("peers = %+v, want %+v", bundle.Peers, want)
	}
}

func TestConfigHandlerDropsAgentRulesForOldSidecars(t *testing.T) {
	h, c := newHandler(t)
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "delegation", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
			{Name: "no-admin", Action: kapv1alpha1.RuleActionDeny, Match: kapv1alpha1.RuleMatch{Agents: []string{"team-b/admin"}}},
			{Name: "no-shell", Action: kapv1alpha1.RuleActionDeny, Match: kapv1alpha1.RuleMatch{Tools: []string{"shell/*"}}},
		}},
	}
	if err := c.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	rules := func(query string) (names []string, version string) {
		t.Helper()
		var b config.Bundle
		if err := json.Unmarshal(get(h, "agent", query).Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		for i := range b.Policies {
			if b.Policies[i].Name == "delegation" {
				for _, r := range b.Policies[i].Spec.Rules {
					names = append(names, r.Name)
				}
			}
		}
		return names, b.Version
	}
	current, version := rules("?features=" + config.FeatureApprovals + "," + config.FeatureA2A)
	if len(current) != 2 {
		t.Errorf("rules for a current sidecar = %v", current)
	}
	old, oldVersion := rules("?features=" + config.FeatureApprovals)
	if len(old) != 1 || old[0] != "no-shell" || oldVersion == version {
		t.Errorf("rules for an old sidecar = %v, versions %s and %s", old, version, oldVersion)
	}
}
